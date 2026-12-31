package incuspool

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// Event contains only allowlisted fields. Incus metadata can contain WS secrets,
// log messages, credentials and user-supplied configuration.
type Event struct {
	HostID    string    `json:"host_id"`
	Location  string    `json:"location"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload"`
}

type Operation struct {
	ID         string         `json:"id"`
	StatusCode api.StatusCode `json:"status_code"`
	MayCancel  bool           `json:"may_cancel"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// Hub owns the event stream for one host and its configured project.
type Hub struct {
	started chan struct{}
	// A session joins its resync before reconnecting, so only one list request can be outstanding.
	snapshotChanges map[string]bool
	host            string
	server          incus.InstanceServer
	ctx             context.Context
	stop            context.CancelFunc
	done            chan struct{}
	workers         sync.WaitGroup

	mu         sync.Mutex
	online     bool
	generation uint64
	listeners  map[chan Event]struct{}
	ops        map[string]Operation
	recent     []string
	pending    map[*mutation]struct{}
	waiting    map[string]bool
	slots      chan struct{}
}

func newHub(host string, server incus.InstanceServer) *Hub {
	ctx, stop := context.WithCancel(context.Background())
	h := &Hub{started: make(chan struct{}),
		host: host, server: server, ctx: ctx, stop: stop,
		done:      make(chan struct{}),
		listeners: make(map[chan Event]struct{}),
		ops:       make(map[string]Operation),
		waiting:   make(map[string]bool),
		slots:     make(chan struct{}, 8),
	}
	go h.run()
	return h
}

func (h *Hub) Close() { h.stop(); <-h.done }

// Subscribe returns a bounded feed. A lagging subscriber is disconnected and
// must fetch fresh state before continuing. Always call the release function.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	h.mu.Lock()
	if h.ctx.Err() != nil {
		close(ch)
	} else {
		h.listeners[ch] = struct{}{}
	}
	h.mu.Unlock()
	return ch, func() { h.mu.Lock(); defer h.mu.Unlock(); h.remove(ch) }
}

func (h *Hub) remove(ch chan Event) {
	if _, ok := h.listeners[ch]; ok {
		delete(h.listeners, ch)
		close(ch)
	}
}

func (h *Hub) publishLocked(e Event) {
	e.HostID = h.host
	for ch := range h.listeners {
		select {
		case ch <- e:
		default:
			h.remove(ch)
		}
	}
}

func (h *Hub) run() {
	defer close(h.done)
	defer h.workers.Wait()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for ch := range h.listeners {
			h.remove(ch)
		}
	}()
	for h.ctx.Err() == nil {
		conn, err := h.subscribe()
		if err == nil {
			h.session(conn)
		}
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (h *Hub) subscribe() (*websocket.Conn, error) {
	info, err := h.server.GetConnectionInfo()
	if err != nil {
		return nil, err
	}
	project := "&project=" + url.QueryEscape(info.Project)
	conn, err := h.server.RawWebsocket("/events?type=operation,logging,lifecycle" + project)
	// Incus rejects the entire subscription if logging is privileged.
	if api.StatusErrorCheck(err, 403) && h.ctx.Err() == nil {
		return h.server.RawWebsocket("/events?type=operation,lifecycle" + project)
	}
	return conn, err
}

func (h *Hub) session(conn *websocket.Conn) {
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	// A bounded read and periodic ping also detect half-open connections.
	conn.SetReadLimit(16 << 20)
	pong := func(string) error { return conn.SetReadDeadline(time.Now().Add(90 * time.Second)) }
	conn.SetPongHandler(pong)
	if err := pong(""); err != nil {
		_ = conn.Close()
		return
	}
	h.workers.Go(func() {
		defer func() { _ = conn.Close() }()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					return
				}
			}
		}
	})
	h.mu.Lock()
	h.generation++
	if h.generation == 1 {
		close(h.started)
	}
	h.online = true
	h.mu.Unlock()
	// Start reading immediately. A reconnect snapshot may take several requests.
	synced := make(chan struct{})
	go func() { defer close(synced); h.resync(ctx) }()
	for {
		var event api.Event
		if err := conn.ReadJSON(&event); err != nil {
			break
		}
		if event.Project != "" {
			info, err := h.server.GetConnectionInfo()
			if err != nil || event.Project != info.Project {
				continue
			}
		}
		h.receive(event)
	}
	cancel()
	h.mu.Lock()
	h.online = false
	for id := range h.ops {
		h.fallbackLocked(id)
	}
	h.mu.Unlock()
	<-synced
}

func (h *Hub) receive(e api.Event) {
	out := Event{Location: e.Location, Timestamp: e.Timestamp, Type: e.Type}
	switch e.Type {
	case api.EventTypeOperation:
		var op api.Operation
		if json.Unmarshal(e.Metadata, &op) == nil {
			if op.Location == "" {
				op.Location = e.Location
			}
			h.record(op)
		}
		return
	case api.EventTypeLifecycle:
		var life struct {
			Action string `json:"action"`
		}
		if json.Unmarshal(e.Metadata, &life) != nil {
			return
		}
		out.Payload = life
	case api.EventTypeLogging:
		var log struct {
			Level string `json:"level"`
		}
		if json.Unmarshal(e.Metadata, &log) != nil {
			return
		}
		out.Payload = log
	default:
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(out)
}

// Refresh list data after the socket is established. Incus does not replay
// missed events. Restricted certificates may only allow some resource kinds.
func (h *Hub) resync(ctx context.Context) {
	h.refreshOperations()
	lists := map[string]func() ([]string, error){
		"instances":     func() ([]string, error) { return h.server.GetInstanceNames(api.InstanceTypeAny) },
		"profiles":      h.server.GetProfileNames,
		"images":        h.server.GetImageFingerprints,
		"networks":      h.server.GetNetworkNames,
		"storage-pools": h.server.GetStoragePoolNames,
		"projects":      h.server.GetProjectNames,
	}
	resources := make(map[string][]string)
	for kind, list := range lists {
		if ctx.Err() != nil {
			return
		}
		if names, err := list(); err == nil {
			resources[kind] = names
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if ctx.Err() == nil {
		h.publishLocked(Event{Type: "resync", Timestamp: time.Now(), Payload: resources})
	}
}

var errOffline = &Error{Status: 503, Code: "event_stream_unavailable", Message: "Event subscription unavailable"}

func (h *Hub) ready() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.online || h.ctx.Err() != nil {
		return errOffline
	}
	return nil
}

// The ID is unknown until the action returns. Retain evicted completions only
// for the lifetime of each outstanding HTTP request.
type mutation struct{ evicted map[string]Operation }

// Mutate runs an authorized async action only on an established subscription.
// Never repeat the action if its response races a disconnect.
func (h *Hub) Mutate(action func(incus.InstanceServer) (incus.Operation, error)) (Operation, error) {
	h.mu.Lock()
	if !h.online || h.ctx.Err() != nil {
		h.mu.Unlock()
		return Operation{}, errOffline
	}
	generation := h.generation
	m := &mutation{}
	if h.pending == nil {
		h.pending = make(map[*mutation]struct{})
	}
	h.pending[m] = struct{}{}
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.pending, m); h.mu.Unlock() }()
	pending, err := action(h.server)
	if err != nil {
		return Operation{}, Normalize(err)
	}
	if pending == nil {
		return Operation{}, errors.New("missing operation")
	}
	op := pending.Get()
	if op.ID == "" {
		return Operation{}, errors.New("missing operation ID")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// An event can arrive before the HTTP response.
	if complete, ok := m.evicted[op.ID]; ok {
		return complete, nil
	}
	if _, ok := h.ops[op.ID]; !ok {
		h.recordLocked(op)
	}
	if !h.online || generation != h.generation {
		h.fallbackLocked(op.ID)
	}
	return h.ops[op.ID], nil
}

// Cancel checks current server state, including operations created elsewhere.
func (h *Hub) Cancel(id string) error {
	if err := h.ready(); err != nil {
		return err
	}
	op, _, err := h.server.GetOperation(id)
	if err != nil {
		return Normalize(err)
	}
	if op.ID != id || !op.MayCancel || op.StatusCode.IsFinal() {
		return &Error{409, "not_cancelable", "Operation cannot be cancelled", 0}
	}
	if err = h.ready(); err != nil {
		return err
	}
	return Normalize(h.server.DeleteOperation(id))
}

// WaitReady lets a newly created project stream complete its first handshake.
// Mutate checks the live stream again before submitting the request.
func (h *Hub) WaitReady(ctx context.Context) error {
	select {
	case <-h.started:
		return h.ready()
	case <-h.ctx.Done():
		return errOffline
	case <-ctx.Done():
		return errOffline
	}
}
