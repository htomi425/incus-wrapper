package incuspool

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/config"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

func nextEvent(t *testing.T, feed <-chan Event, kind string) Event {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case e, ok := <-feed:
			if !ok {
				t.Fatal("feed closed")
			}
			if e.Type == kind {
				return e
			}
		case <-timer.C:
			t.Fatalf("no %s event", kind)
		}
	}
}

// Exercise the real SDK over a Unix socket, including the WebSocket upgrade.
func TestHub(t *testing.T) {
	var streams, lists, deletes, waits, refusals atomic.Int32
	var allowed atomic.Bool
	sockets := make(chan *websocket.Conn, 4)
	start := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond := func(metadata any) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(api.ResponseRaw{Type: api.SyncResponse, Metadata: metadata}); err != nil {
				t.Error(err)
			}
		}
		switch r.URL.Path {
		case "/", "/1.0":
			fixture(w, r)
		case "/1.0/events":
			want := "operation,logging,lifecycle"
			if streams.Load() > 0 {
				if r.URL.Query().Get("type") == want {
					refusals.Add(1)
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `{"type":"error","error_code":403,"error":"Forbidden"}`)
					return
				}
				want = "operation,lifecycle"
			}
			if r.URL.Query().Get("type") != want || r.URL.Query().Get("project") != "lab" {
				t.Errorf("wrong subscription %s", r.URL)
			}
			select {
			case <-start:
			case <-r.Context().Done():
				return
			}
			// Only the local SDK (no browser Origin) should connect to this fixture.
			up := websocket.Upgrader{CheckOrigin: func(req *http.Request) bool { return len(req.Header.Values("Origin")) == 0 }}
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			streams.Add(1)
			sockets <- conn
		case "/1.0/operations":
			lists.Add(1)
			if streams.Load() > 1 {
				_, _ = fmt.Fprint(w, `{"type":"sync","metadata":{"running":[{"id":"new","status_code":103}]}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"type":"sync","metadata":{}}`)
		case "/1.0/instances":
			if r.Method == "POST" {
				if streams.Load() != 1 {
					t.Error("mutation without exactly one subscription")
				}
				w.WriteHeader(202)
				_, _ = fmt.Fprint(w, `{"type":"async","metadata":{"id":"job","status_code":103,"metadata":{"fds":"sentinel"}}}`)
				return
			}
			respond([]string{fmt.Sprintf("/1.0/instances/i%d", streams.Load())})
		case "/1.0/operations/job/wait":
			waits.Add(1)
			if r.URL.Query().Get("timeout") != "5" {
				t.Error("unbounded wait")
			}
			_, _ = fmt.Fprint(w, `{"type":"sync","metadata":{"id":"job","status_code":200}}`)
		case "/1.0/operations/job":
			if r.Method == "DELETE" {
				deletes.Add(1)
			}
			respond(api.Operation{ID: "job", StatusCode: api.Running, MayCancel: allowed.Load()})
		default:
			_, _ = fmt.Fprint(w, `{"type":"sync","metadata":[]}`)
		}
	}))
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "events.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	p := New([]config.Host{{ID: "a", Transport: "unix", UnixSocket: path, DefaultProject: "lab"}}, config.Options{})
	defer p.Close()
	hub, err := p.Hub("a")
	if err != nil {
		t.Fatal(err)
	}
	again, err := p.Hub("a")
	if err != nil || again != hub {
		t.Fatal("duplicate hub")
	}
	feed, release := hub.Subscribe()
	defer release()
	create := func(s incus.InstanceServer) (incus.Operation, error) {
		op, _, err := s.RawOperation("POST", "/instances", nil, "")
		return op, err
	}
	if _, err := hub.Mutate(create); !errors.Is(err, errOffline) {
		t.Fatal("allowed before subscription")
	}
	close(start)
	nextEvent(t, feed, "resync")
	conn := <-sockets
	op, err := hub.Mutate(create)
	if err != nil || op.StatusCode != 103 {
		t.Fatalf("mutate: %v %v", op, err)
	}
	nextEvent(t, feed, "operation")
	var conflict *Error
	if !errors.As(hub.Cancel("job"), &conflict) || conflict.Status != 409 || deletes.Load() != 0 {
		t.Fatal("cancel should be refused")
	}
	allowed.Store(true)
	if err := hub.Cancel("job"); err != nil || deletes.Load() != 1 {
		t.Fatalf("cancel: %v", err)
	}
	for _, kind := range []string{"logging", "lifecycle", "operation"} {
		if err := conn.WriteJSON(api.Event{Type: kind, Location: "member", Metadata: json.RawMessage(`{"level":"info","action":"started","id":"job","status_code":104,"metadata":{"fds":"sentinel"},"message":"sentinel"}`)}); err != nil {
			t.Fatal(err)
		}
		e := nextEvent(t, feed, kind)
		data, err := json.Marshal(e)
		if err != nil || e.HostID != "a" || e.Location != "member" || strings.Contains(string(data), "sentinel") {
			t.Fatal("unsafe event envelope")
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	final := nextEvent(t, feed, "operation").Payload.(Operation)
	if final.StatusCode != api.Success || waits.Load() != 1 {
		t.Fatalf("fallback: %+v", final)
	}
	refreshed := nextEvent(t, feed, "resync")
	second := <-sockets
	defer func() { _ = second.Close() }()
	names := refreshed.Payload.(map[string][]string)["instances"]
	if refusals.Load() != 1 || len(names) != 1 || names[0] != "i2" || lists.Load() != 2 || len(hub.Operations()) != 2 {
		t.Fatalf("incomplete resync: %v %v", names, hub.Operations())
	}
}

func TestTrackerOrdering(t *testing.T) {
	h := &Hub{online: true, ops: make(map[string]Operation)}
	h.record(api.Operation{ID: "a", StatusCode: api.Success})
	h.record(api.Operation{ID: "a", StatusCode: api.Running})
	if h.Operations()[0].StatusCode != api.Success {
		t.Fatal("terminal state regressed")
	}
	for i := range 120 {
		h.record(api.Operation{ID: fmt.Sprint(i), StatusCode: api.Cancelled})
	}
	if len(h.Operations()) != 100 {
		t.Fatal("completed history not bounded")
	}
}

type earlyResult struct{ incus.Operation }

func (earlyResult) Get() api.Operation {
	return api.Operation{ID: "fast", StatusCode: api.OperationCreated}
}

func TestEventBeforeResponse(t *testing.T) {
	h := &Hub{ctx: t.Context(), online: true, ops: make(map[string]Operation), listeners: make(map[chan Event]struct{})}
	slow, release := h.Subscribe()
	defer release()
	result, err := h.Mutate(func(incus.InstanceServer) (incus.Operation, error) {
		h.record(api.Operation{ID: "fast", StatusCode: api.Success})
		for i := range 105 {
			h.record(api.Operation{ID: fmt.Sprint(i), StatusCode: api.Success})
		}
		return earlyResult{}, nil
	})
	if err != nil || result.StatusCode != api.Success {
		t.Fatal("early completion overwritten")
	}
	for range 40 {
		h.receive(api.Event{Type: "logging", Metadata: json.RawMessage(`{"level":"info"}`)})
	}
	select {
	case _, ok := <-slow:
		if !ok {
			t.Fatal("expected buffered events")
		}
	default:
		t.Fatal("no events")
	}
	if len(h.listeners) != 0 {
		t.Fatal("lagging subscriber still registered")
	}
}

type flakyWait struct {
	incus.InstanceServer
	calls int
}

func (s *flakyWait) GetOperationWait(id string, timeout int) (*api.Operation, string, error) {
	s.calls++
	if s.calls == 1 {
		return nil, "", errors.New("temporary outage")
	}
	return &api.Operation{ID: id, StatusCode: api.Success}, "", nil
}

func TestWaitRetriesAfterReconnect(t *testing.T) {
	srv := &flakyWait{}
	h := &Hub{server: srv, ctx: t.Context(), online: true, ops: map[string]Operation{"a": {ID: "a", StatusCode: api.Running}}, slots: make(chan struct{}, 1), waiting: map[string]bool{"a": true}}
	h.wait("a")
	if srv.calls != 2 || h.ops["a"].StatusCode != api.Success || h.waiting["a"] {
		t.Fatal("recovery stopped without confirmation")
	}
}

type reconnectWait struct {
	incus.InstanceServer
	hub   *Hub
	calls int
}

func (s *reconnectWait) GetOperationWait(id string, timeout int) (*api.Operation, string, error) {
	s.calls++
	if s.calls == 1 {
		s.hub.mu.Lock()
		s.hub.online = true
		s.hub.generation++
		s.hub.mu.Unlock()
		return &api.Operation{ID: id, StatusCode: api.Running}, "", nil
	}
	return nil, "", api.StatusErrorf(404, "expired")
}

func TestStalePollThenRemoval(t *testing.T) {
	h := &Hub{
		ctx: t.Context(), ops: map[string]Operation{"a": {ID: "a", StatusCode: api.Running}},
		slots: make(chan struct{}, 1), waiting: map[string]bool{"a": true}, listeners: make(map[chan Event]struct{}),
	}
	srv := &reconnectWait{hub: h}
	h.server = srv
	feed, release := h.Subscribe()
	defer release()
	h.wait("a")
	if srv.calls != 2 || len(h.Operations()) != 0 || h.waiting["a"] {
		t.Fatal("stale poll stopped recovery")
	}
	e := nextEvent(t, feed, "operation")
	if e.Payload != (Removal{ID: "a", Removed: true, Outcome: "unknown"}) {
		t.Fatalf("unexpected payload: %#v", e.Payload)
	}
}

// Model completion and eviction while an earlier HTTP response is in flight.
type delayedResponse struct {
	incus.InstanceServer
	hub *Hub
}

func (s delayedResponse) evict() {
	s.hub.record(api.Operation{ID: "a", StatusCode: api.Success})
	for i := range 100 {
		s.hub.record(api.Operation{ID: fmt.Sprint(i), StatusCode: api.Success})
	}
}

func (s delayedResponse) GetOperations() ([]api.Operation, error) {
	s.evict()
	return []api.Operation{{ID: "a", StatusCode: api.Running}}, nil
}

func (s delayedResponse) GetOperationWait(id string, timeout int) (*api.Operation, string, error) {
	s.evict()
	return &api.Operation{ID: id, StatusCode: api.Running}, "", nil
}

func TestEvictedCompletionCannotBeResurrected(t *testing.T) {
	for _, kind := range []string{"snapshot", "wait"} {
		t.Run(kind, func(t *testing.T) {
			h := &Hub{
				ctx: t.Context(), online: true, ops: map[string]Operation{"a": {ID: "a", StatusCode: api.Running}},
				slots: make(chan struct{}, 1), waiting: map[string]bool{},
			}
			h.server = delayedResponse{hub: h}
			if kind == "snapshot" {
				h.refreshOperations()
			} else {
				h.waiting["a"] = true
				h.wait("a")
			}
			if _, ok := h.ops["a"]; ok || len(h.ops) != 100 || h.waiting["a"] || h.snapshotChanges != nil {
				t.Fatal("stale response restored an evicted operation or left tracking state")
			}
		})
	}
}

type retryInfo struct {
	incus.InstanceServer
	attempts int
	dial     chan struct{}
}

func (s *retryInfo) GetConnectionInfo() (*incus.ConnectionInfo, error) {
	s.attempts++
	if s.attempts == 1 {
		return nil, errors.New("temporary failure")
	}
	return &incus.ConnectionInfo{Project: "default"}, nil
}

func (s *retryInfo) RawWebsocket(string) (*websocket.Conn, error) {
	select {
	case s.dial <- struct{}{}:
	default:
	}
	return nil, errors.New("offline")
}

func TestInfoRetryAndOfflineStatus(t *testing.T) {
	s := &retryInfo{dial: make(chan struct{}, 1)}
	h := newHub("a", s)
	defer h.Close()
	err := h.Cancel("job")
	if err != errOffline || Normalize(err) != errOffline || errOffline.Status != 503 || errOffline.Code != "event_stream_unavailable" {
		t.Fatal("lost offline status")
	}
	select {
	case <-s.dial:
	case <-time.After(5 * time.Second):
		t.Fatal("connection info not retried")
	}
}
