package guard

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	"golang.org/x/crypto/bcrypt"
)

const origin = "https://ui.example.org"
const path = "/api/v1/hosts/a/instances/app"
const issuePath = "/api/v1/hosts/a/confirm-tokens"
const issueBody = `{"action":"instance.delete","target":"a/app"}`

type fixture struct {
	t       *testing.T
	handler http.Handler
	guard   *Guard
	log     bytes.Buffer
	pass    string
	calls   int
}
type client struct {
	f      *fixture
	cookie *http.Cookie
	csrf   string
}

func setup(t *testing.T, operatorCanDelete bool) *fixture {
	t.Helper()
	f := &fixture{t: t, pass: rand.Text()}
	hash, err := bcrypt.GenerateFromPassword([]byte(f.pass), 10)
	if err != nil {
		t.Fatal(err)
	}
	users := "users:\n"
	for _, name := range []string{"admin", "second", "operator", "viewer"} {
		role := name
		if name == "second" {
			role = "admin"
		}
		users += fmt.Sprintf("  - {id: %s, username: %s, role: %s, password_hash: '%s', enabled: true}\n", name, name, role, hash)
	}
	file := filepath.Join(t.TempDir(), "users.yaml")
	if err := os.WriteFile(file, []byte(users), 0600); err != nil {
		t.Fatal(err)
	}
	access, err := auth.New(auth.Options{PublicOrigin: origin, UsersFile: file, TTL: time.Hour, OperatorCanDelete: operatorCanDelete})
	if err != nil {
		t.Fatal(err)
	}
	pool := incuspool.New([]config.Host{{ID: "a", DefaultProject: "lab"}, {ID: "b"}, {ID: "rack/one"}, {ID: "ro", ReadOnly: true}}, config.Options{})
	t.Cleanup(pool.Close)
	logger := audit.New(&f.log)
	f.guard = New(pool, access, logger, time.Minute)
	f.guard.execute = func(_ context.Context, b binding) (incuspool.Operation, error) {
		f.calls++
		return incuspool.Operation{ID: "operation-id", StatusCode: 103}, nil
	}
	mux := http.NewServeMux()
	f.guard.Register(mux)
	f.handler = logger.Wrap(access.Handler(mux, template.Must(template.New("login").Parse("{{.}}"))))
	return f
}

func (c client) request(method, url, body string, want int) *httptest.ResponseRecorder {
	c.f.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, origin+url, strings.NewReader(body))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer sentinel")
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	r.Header.Set("X-CSRF-Token", c.csrf)
	c.f.handler.ServeHTTP(w, r)
	if w.Code != want {
		c.f.t.Fatalf("%s %s returned %d, want %d", method, url, w.Code, want)
	}
	return w
}

func (f *fixture) login(name string) client {
	f.t.Helper()
	c := client{f: f}
	page := c.request("GET", "/login", "", 200)
	c.cookie = page.Result().Cookies()[0]
	c.csrf = page.Body.String()
	login := c.request("POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, name, f.pass), 200)
	var out struct {
		Data struct {
			CSRF string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	c.csrf = out.Data.CSRF
	for _, cookie := range login.Result().Cookies() {
		if cookie.MaxAge > 0 {
			c.cookie = cookie
		}
	}
	return c
}

func (c client) issue(body string) string {
	c.f.t.Helper()
	w := c.request("POST", issuePath, body, 200)
	var out struct {
		Data struct {
			Token string `json:"confirm_token"`
		} `json:"data"`
	}
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Data.Token == "" {
		c.f.t.Fatal("missing token")
	}
	return out.Data.Token
}
func confirm(value, target string) string {
	return fmt.Sprintf(`{"confirm_token":%q,"confirm_target":%q}`, value, target)
}

func TestCritical(t *testing.T) {
	f := setup(t, false)
	admin := f.login("admin")
	other := f.login("second")
	operator := f.login("operator")
	operator.request("POST", issuePath, issueBody, 403)
	f.login("viewer").request("POST", issuePath, issueBody, 403)
	admin.request("DELETE", path, "{}", 400)
	admin.request("DELETE", path, confirm("", "a/app"), 403)
	tok := admin.issue(issueBody)
	body := confirm(tok, "a/app")
	admin.request("DELETE", path, confirm(tok, "a/App"), 400)
	other.request("DELETE", path, body, 403)
	admin.request("DELETE", path+"?project=different", body, 403)
	admin.request("DELETE", path+"?project=lab&project=other", body, 400)
	admin.request("DELETE", path+"2", confirm(tok, "a/app2"), 403)
	admin.request("DELETE", strings.Replace(path, "/a/", "/b/", 1)+"?project=lab", confirm(tok, "b/app"), 403)
	admin.request("DELETE", path+"/snapshots/s", body, 403)
	if f.calls != 0 {
		t.Fatal("unauthorized dispatch")
	}
	w := admin.request("DELETE", path+"?project=lab", body, 202)
	admin.request("DELETE", path, body, 403)
	if f.calls != 1 {
		t.Fatal("token replay")
	}
	admin.request("POST", issuePath, `{"Authorization":"sentinel","metadata":{"fds":"sentinel"},"config":{"user.data":"sentinel","cloud-init.data":"sentinel","environment.key":"sentinel","systemd.credential.foo":"sentinel"}}`, 400)
	for _, s := range []string{f.pass, admin.csrf, admin.cookie.Value, tok, "sentinel", "Authorization", "fds"} {
		if strings.Contains(f.log.String(), s) {
			t.Fatal("secret leaked into audit")
		}
	}
	found := false
	for _, line := range bytes.Split(bytes.TrimSpace(f.log.Bytes()), []byte("\n")) {
		var rec audit.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.RequestID == w.Header().Get("X-Request-ID") && rec.Result == "accepted" {
			found = true
			if rec.Timestamp.IsZero() || rec.Action != deleteInstance || rec.Actor != "admin" || rec.Role != "admin" || rec.ClientIP == "" || rec.HostID != "a" || rec.Project != "lab" || rec.Target != "a/app" || rec.Risk != "critical" || !rec.Confirmed || rec.OperationID != "operation-id" || rec.Status != 202 || rec.Error != "" {
				t.Fatal("incomplete audit record")
			}
		}
	}
	if !found {
		t.Fatal("missing acceptance audit")
	}
}

func TestRisk(t *testing.T) {
	f := setup(t, true)
	c := f.login("operator")
	ro := strings.Replace(path, "/a/", "/ro/", 1)
	c.request("POST", ro+"/state", `{"action":"stop","force":true}`, 403)
	c.request("POST", ro+"/state", `{"action":"force-stop"}`, 403)
	c.request("POST", ro+"/snapshots/s/restore", "", 403)
	c.request("DELETE", ro, "", 403)
	c.request("POST", "/api/v1/hosts/ro/confirm-tokens", strings.Replace(issueBody, "a/app", "ro/app", 1), 403)
	c.request("POST", issuePath, `{"action":"unknown","target":"a/app"}`, 400)
	if f.calls != 0 {
		t.Fatal("read-only dispatch")
	}
	c.request("DELETE", path, confirm(c.issue(issueBody), "a/app"), 202)
	proof := confirm(c.issue(`{"action":"snapshot.delete","target":"a/app","snapshot":"s"}`), "a/app")
	c.request("DELETE", path+"/snapshots/other", proof, 403)
	c.request("DELETE", path+"/snapshots/s", proof, 202)
	f.guard.execute = func(context.Context, binding) (incuspool.Operation, error) {
		return incuspool.Operation{}, errors.New("sentinel")
	}
	c.request("POST", path+"/state", `{"action":"force-stop"}`, 502)
	if strings.Contains(f.log.String(), "sentinel") {
		t.Fatal("raw error leaked")
	}
}

func TestExpiryAndReplay(t *testing.T) {
	now := time.Now()
	store := tokens{entries: make(map[[32]byte]confirmation), ttl: time.Minute, now: func() time.Time { return now }}
	b := binding{actor: "admin", action: deleteInstance}
	expired, deadline := store.issue(b)
	now = deadline
	if store.consume(expired, b) {
		t.Fatal("expired token accepted")
	}
	valid, _ := store.issue(b)
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if store.consume(valid, b) {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("non-atomic consumption")
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, errors.New("unavailable") }
func TestAuditFailureBlocksDispatch(t *testing.T) {
	f := setup(t, false)
	c := f.login("admin")
	proof := confirm(c.issue(issueBody), "a/app")
	f.guard.audit = audit.New(failedWriter{})
	c.request("DELETE", path, proof, 503)
	if f.calls != 0 {
		t.Fatal("mutation sent despite failed intent log")
	}
}

func TestQuotaIsolation(t *testing.T) {
	now := time.Now()
	store := tokens{entries: make(map[[32]byte]confirmation), ttl: time.Minute, now: func() time.Time { return now }}
	for range actorLimit {
		if tok, _ := store.issue(binding{actor: "a"}); tok == "" {
			t.Fatal("early refusal")
		}
	}
	if tok, _ := store.issue(binding{actor: "a"}); tok != "" {
		t.Fatal("quota exceeded")
	}
	if tok, _ := store.issue(binding{actor: "b"}); tok == "" {
		t.Fatal("shared quota")
	}
	now = now.Add(time.Minute)
	if tok, _ := store.issue(binding{actor: "a"}); tok == "" {
		t.Fatal("expired entries not released")
	}
}

func TestRefusalsAndEscapedHost(t *testing.T) {
	f := setup(t, false)
	operator := f.login("operator")
	operator.request("DELETE", path+"?project=lab", "{}", 403)
	operator.csrf = "invalid"
	operator.request("DELETE", path, "{}", 403)
	for _, want := range []string{"role_denied", "csrf_denied"} {
		var rec audit.Record
		lines := bytes.Split(bytes.TrimSpace(f.log.Bytes()), []byte("\n"))
		i := len(lines) - 1
		if want == "role_denied" {
			i--
		}
		if err := json.Unmarshal(lines[i], &rec); err != nil || rec.Error != want {
			t.Fatal("missing denial code")
		}
		if want == "role_denied" && (rec.Risk != "critical" || rec.Target != "a/app" || rec.Action != deleteInstance || rec.Project != "lab") {
			t.Fatal("missing destructive context")
		}
	}
	admin := f.login("admin")
	admin.request("POST", "/api/v1/hosts/rack%2Fone/confirm-tokens", strings.Replace(issueBody, "a/app", "rack/one/app", 1), 200)
}
