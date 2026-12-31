package terminal

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	"golang.org/x/crypto/bcrypt"
)

func TestReservation(t *testing.T) {
	now := time.Now()
	s := New(nil, nil, nil, Limits{PerUser: 1})
	s.now = func() time.Time { return now }
	target := ticket{actor: "alice", host: "a", project: "lab", name: "app", kind: "console"}
	first, expires := s.reserve(target)
	if first == "" || expires.Sub(now) != 30*time.Second {
		t.Fatal("ticket lifetime")
	}
	if id, _ := s.reserve(target); id != "" {
		t.Fatal("pending limit")
	}
	now = expires
	if _, ok := s.claim(first, "alice"); ok {
		t.Fatal("expired ticket")
	}
	id, _ := s.reserve(target)
	if _, ok := s.claim(id, "bob"); ok {
		t.Fatal("actor mismatch")
	}
	var wg sync.WaitGroup
	var count atomic.Int32
	for range 16 {
		wg.Go(func() {
			if got, ok := s.claim(id, "alice"); ok {
				count.Add(1)
				got.expires = time.Time{}
				if got != target {
					t.Error("changed target")
				}
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("claim count")
	}
	if extra, _ := s.reserve(target); extra != "" {
		t.Fatal("active limit")
	}
	s.release("alice")
	if extra, _ := s.reserve(target); extra == "" {
		t.Fatal("slot not released")
	}
}

const origin = "https://ui.example.org"
const endpoint = "/api/v1/hosts/a/instances/app/exec-session?project=lab"

type fixture struct {
	stop    context.CancelFunc
	t       *testing.T
	service *Service
	server  *httptest.Server
	cookie  *http.Cookie
	csrf    string
	log     lockedLog
}

type lockedLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (l *lockedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Write(b)
}
func (l *lockedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.data.String() }

func setup(t *testing.T, socket string, idle time.Duration) *fixture {
	t.Helper()
	pass := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), 10)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "users.yaml")
	users := fmt.Sprintf("users:\n  - {id: alice, username: alice, role: operator, allowed_hosts: [a, ro], enabled: true, password_hash: '%s'}\n", hash)
	if err := os.WriteFile(file, []byte(users), 0600); err != nil {
		t.Fatal(err)
	}
	access, err := auth.New(auth.Options{UsersFile: file, TTL: time.Hour, PublicOrigin: origin})
	if err != nil {
		t.Fatal(err)
	}
	pool := incuspool.New([]config.Host{{ID: "a", Transport: "unix", UnixSocket: socket}, {ID: "ro", ReadOnly: true}, {ID: "other"}}, config.Options{})
	t.Cleanup(pool.Close)
	f := &fixture{t: t}
	logger := audit.New(&f.log)
	f.service = New(pool, access, logger, Limits{Idle: idle, PerUser: 1})
	f.service.recheck = 20 * time.Millisecond
	mux := http.NewServeMux()
	f.service.Register(mux)
	ctx, stop := context.WithCancel(t.Context())
	f.stop = stop
	t.Cleanup(stop)
	f.server = httptest.NewUnstartedServer(logger.Wrap(access.Handler(mux, template.Must(template.New("login").Parse("{{.}}")))))
	f.server.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	f.server.Start()
	t.Cleanup(f.server.Close)
	page := f.request("GET", "/login", "", 200)
	f.cookie = page.Result().Cookies()[0]
	f.csrf = page.Body.String()
	login := f.request("POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":"alice","password":%q}`, pass), 200)
	var out struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		}
	}
	if err := json.Unmarshal(login.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	f.csrf = out.Data.CSRF
	for _, cookie := range login.Result().Cookies() {
		if cookie.MaxAge > 0 {
			f.cookie = cookie
		}
	}
	return f
}

func (f *fixture) request(method, path, body string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	if f.cookie != nil {
		r.AddCookie(f.cookie)
		r.Header.Set("X-CSRF-Token", f.csrf)
	}
	f.server.Config.Handler.ServeHTTP(w, r)
	if w.Code != status {
		f.t.Fatalf("HTTP %d want %d", w.Code, status)
	}
	return w
}

func (f *fixture) dial(id, site string, status int) *websocket.Conn {
	f.t.Helper()
	h := http.Header{"Origin": {site}, "Cookie": {f.cookie.Name + "=" + f.cookie.Value}}
	c, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/ws/sessions/"+id, h)
	if res == nil || res.StatusCode != status || (err == nil) != (status == 101) {
		f.t.Fatalf("unexpected WS response, want %d", status)
	}
	if c != nil {
		f.t.Cleanup(func() { _ = c.Close() })
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	return c
}

func TestRecheck(t *testing.T) {
	f := setup(t, "", time.Minute)
	for _, host := range []string{"ro", "other"} {
		f.request("POST", strings.Replace(endpoint, "/a/", "/"+host+"/", 1), `{"type":"exec"}`, 403)
		// Simulate a ticket minted before permissions changed.
		id, _ := f.service.reserve(ticket{actor: "alice", host: host, project: "lab", kind: "exec", name: "app"})
		f.dial(id, origin, 403)
	}
	f.request("POST", endpoint, `{"type":"vga"}`, 400)
	f.request("POST", endpoint+"&project=x", `{"type":"console"}`, 400)
}
