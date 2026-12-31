// Package terminal brokers single-use browser attachments to Incus PTYs.
package terminal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
)

type Limits struct {
	Idle    time.Duration
	PerUser int
}

type ticket struct {
	actor, host, project, name, kind string
	expires                          time.Time
}

type Service struct {
	pool     *incuspool.Pool
	access   *auth.Service
	logger   *audit.Logger
	limits   Limits
	now      func() time.Time
	recheck  time.Duration
	mu       sync.Mutex
	pending  map[[32]byte]ticket
	active   map[string]int
	stopping bool
	drained  chan struct{}
}

func New(pool *incuspool.Pool, access *auth.Service, logger *audit.Logger, limits Limits) *Service {
	return &Service{drained: make(chan struct{}), pool: pool, access: access, logger: logger, limits: limits, now: time.Now, recheck: 30 * time.Second, pending: make(map[[32]byte]ticket), active: make(map[string]int)}
}
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/hosts/{host}/instances/{name}/exec-session", s.issue)
	mux.HandleFunc("GET /ws/sessions/{id}", s.attach)
}

func (s *Service) reserve(t ticket) (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	count := s.active[t.actor]
	for k, p := range s.pending {
		if !now.Before(p.expires) {
			delete(s.pending, k)
		} else if p.actor == t.actor {
			count++
		}
	}
	if s.stopping || count >= s.limits.PerUser {
		return "", time.Time{}
	}
	id := rand.Text()
	t.expires = now.Add(30 * time.Second)
	s.pending[sha256.Sum256([]byte(id))] = t
	return id, t.expires
}

// Transfer the reservation atomically so concurrent upgrades cannot replay it.
func (s *Service) claim(id, actor string) (ticket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sha256.Sum256([]byte(id))
	t, ok := s.pending[k]
	if s.stopping || !ok || actor != t.actor {
		return ticket{}, false
	}
	delete(s.pending, k)
	if !s.now().Before(t.expires) {
		return ticket{}, false
	}
	s.active[actor]++
	return t, true
}
func (s *Service) release(actor string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[actor]--
	if s.active[actor] == 0 {
		delete(s.active, actor)
	}
	if s.stopping && len(s.active) == 0 {
		close(s.drained)
	}
}

// Drain waits for hijacked handlers (including end audits) after cancellation
// of the server base context. Shutdown alone only waits for ordinary HTTP.
func (s *Service) Drain(ctx context.Context) error {
	s.mu.Lock()
	if !s.stopping {
		s.stopping = true
		if len(s.active) == 0 {
			close(s.drained)
		}
	}
	s.mu.Unlock()
	select {
	case <-s.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func validSegment(v string) bool {
	return v != "" && v != "." && v != ".." && utf8.ValidString(v) && !strings.ContainsAny(v, "/\\") && strings.IndexFunc(v, unicode.IsControl) < 0
}

func (s *Service) allowed(r *http.Request, t ticket) bool {
	u, ok := s.access.Revalidate(r)
	h, exists := s.pool.Host(t.host)
	return ok && u.ID == t.actor && (u.Role == auth.Admin || u.Role == auth.Operator) && u.AllowsHost(t.host) && exists && !h.ReadOnly
}

func (s *Service) issue(w http.ResponseWriter, r *http.Request) {
	t := ticket{actor: auth.Current(r).ID, host: r.PathValue("host"), name: r.PathValue("name")}
	if !s.allowed(r, t) {
		httpapi.Reject(w, 403, "terminal_denied")
		return
	}
	h, _ := s.pool.Host(t.host)
	q, err := url.ParseQuery(r.URL.RawQuery)
	t.project = h.DefaultProject
	if q.Has("project") {
		t.project = q.Get("project")
	}
	if err != nil || len(q["project"]) > 1 || len(q) > 1 || (len(q) == 1 && !q.Has("project")) || !validSegment(t.name) || !validSegment(t.project) {
		httpapi.Reject(w, 400, "invalid_target")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		httpapi.Reject(w, 415, "json_required")
		return
	}
	var body struct {
		Type string `json:"type"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || (body.Type != "exec" && body.Type != "console") {
		httpapi.Reject(w, 400, "invalid_terminal")
		return
	}
	t.kind = body.Type
	if rec := audit.From(r); rec != nil {
		rec.Project = t.project
		rec.Action = "instance." + t.kind + ".issue"
		rec.Risk = "high"
	}
	id, expires := s.reserve(t)
	if id == "" {
		httpapi.Reject(w, 429, "terminal_limit")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"session_id": id, "expires_at": expires.UTC(), "idle_timeout_ms": s.limits.Idle.Milliseconds()}}); err != nil {
		log.Print("cannot send terminal ticket")
	}
}

func (s *Service) attach(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || r.URL.RawQuery != "" || !websocket.IsWebSocketUpgrade(r) {
		httpapi.Reject(w, 400, "invalid_upgrade")
		return
	}
	u := auth.Current(r)
	t, ok := s.claim(r.PathValue("id"), u.ID)
	if !ok {
		httpapi.Reject(w, 403, "invalid_ticket")
		return
	}
	defer s.release(u.ID)
	ip, valid := s.access.ClientIP(r)
	if !valid || !s.allowed(r, t) {
		httpapi.Reject(w, 403, "terminal_denied")
		return
	}
	rec := audit.Record{RequestID: httpapi.RequestID(w), Actor: u.ID, Role: string(u.Role), ClientIP: ip.String(), HostID: t.host, Project: t.project, Target: t.host + "/" + t.name, Risk: "high", Action: "instance." + t.kind + ".start", Result: "authorized", Status: 101}
	up := websocket.Upgrader{CheckOrigin: s.access.OriginOK, HandshakeTimeout: 5 * time.Second}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if s.logger.Write(rec) != nil {
		return
	}
	rec.Action = "instance." + t.kind + ".end"
	rec.Result = s.bridge(r, t, conn)
	if err := s.logger.Write(rec); err != nil {
		log.Print("cannot audit terminal end")
	}
}
