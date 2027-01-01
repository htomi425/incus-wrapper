package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	"github.com/htomi425/incus-wrapper/internal/terminal"
	"github.com/lxc/incus/v7/shared/api"
	"golang.org/x/crypto/bcrypt"
)

const site = "https://ui.example.org"

type mockHost struct {
	canceled   atomic.Bool
	progress   atomic.Int32
	state      atomic.Int32
	notify     chan struct{}
	created    chan api.InstancesPost
	saved      chan api.InstanceSnapshotsPost
	finished   atomic.Bool
	subscribed atomic.Bool
}

func (m *mockHost) serve(w http.ResponseWriter, r *http.Request) {
	resp := api.ResponseRaw{Type: api.SyncResponse, Metadata: []string{}}
	app := api.Instance{Name: "web-01", Project: "lab", Type: "container", StatusCode: api.Running, Location: "member-01", ExpandedConfig: api.ConfigMap{"limits.cpu": "2", "limits.memory": "4GiB", "user.secret": "private-marker"}}
	op := api.Operation{ID: "job-1", Description: "Copying instance", StatusCode: api.Running, MayCancel: true, Metadata: map[string]any{"fds": "private-marker", "progress": map[string]int32{"percent": m.progress.Load()}}}
	if state := m.state.Load(); state != 0 {
		app.StatusCode = api.StatusCode(state)
	}
	if m.canceled.Load() {
		op.StatusCode = api.Cancelled
	}
	if m.finished.Load() {
		op.StatusCode = api.Success
	}
	switch r.URL.Path {
	case "/":
		resp.Metadata = []string{"/1.0"}
	case "/1.0":
		resp.Metadata = map[string]any{"auth": "trusted", "api_extensions": []string{"instances", "projects", "clustering", "network", "storage", "image_locations"}, "environment": map[string]string{"server_version": "7.8.0"}}
	case "/1.0/profiles/default":
		resp.Metadata = map[string]any{"name": "default", "devices": api.DevicesMap{"disk0": {"type": "disk", "path": "/", "size": "10GiB", "pool": "old"}, "lan0": {"type": "nic", "name": "eth0"}}}
	case "/1.0/projects":
		resp.Metadata = []string{"/1.0/projects/lab", "/1.0/projects/dev"}
	case "/1.0/cluster/members":
		resp.Metadata = []string{"/1.0/cluster/members/node-a", "/1.0/cluster/members/node-b"}
	case "/1.0/images", "/1.0/profiles", "/1.0/networks", "/1.0/storage-pools":
		serveInventory(w, r)
		return
	case "/1.0/instances":
		if r.Method == "POST" {
			var req api.InstancesPost
			if !m.subscribed.Load() || json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			m.created <- req
			resp.Type, resp.Metadata = api.AsyncResponse, op
		}
		if r.URL.Query().Get("recursion") == "1" {
			resp.Metadata = []api.Instance{app, {Name: "private-marker", Project: "other"}}
		}
	case "/1.0/instances/web-01/snapshots":
		if r.Method == "POST" {
			var req api.InstanceSnapshotsPost
			if !m.subscribed.Load() || json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			m.saved <- req
			resp.Type, resp.Metadata = api.AsyncResponse, op
		} else {
			resp.Metadata = []string{"/1.0/instances/web-01/snapshots/before-change"}
		}
	case "/1.0/instances/web-01":
		resp.Metadata = app
	case "/1.0/instances/foreign":
		resp.Metadata = api.Instance{Name: "foreign", Project: "other"}
	case "/1.0/operations":
		resp.Metadata = map[string][]api.Operation{"running": {op, {ID: "job-2", StatusCode: api.Running}}}
	case "/1.0/operations/job-1":
		if r.Method == "DELETE" && r.URL.Query().Get("project") == "lab" {
			m.canceled.Store(true)
		}
		resp.Metadata = op
	case "/1.0/events":
		m.subscribed.Store(true)
		up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return len(r.Header.Values("Origin")) == 0 }}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		go func() {
			select {
			case <-m.notify:
				m.progress.Store(78)
				_ = c.WriteJSON(map[string]any{"type": "lifecycle", "project": "other", "metadata": map[string]string{"action": "private-marker"}})
				_ = c.WriteJSON(map[string]any{"type": "operation", "project": "lab", "metadata": op})
			case <-r.Context().Done():
			}
		}()
		_, _, _ = c.ReadMessage()
		return
	}
	if strings.HasPrefix(r.URL.Path, "/1.0/instances") || strings.HasPrefix(r.URL.Path, "/1.0/operations") {
		if r.URL.Query().Get("project") != "lab" {
			w.WriteHeader(403)
			return
		}
	}
	if resp.Type == api.AsyncResponse {
		w.WriteHeader(202)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func mockSocket(t *testing.T, serve http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(serve)
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mock.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return path
}

type uiClient struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
	csrf   string
	audit  bytes.Buffer
	logger *audit.Logger
}

func (c *uiClient) request(method, path, body string, want int) string {
	c.t.Helper()
	r := httptest.NewRequest(method, site+path, strings.NewReader(body))
	r.Header.Set("Origin", site)
	r.Header.Set("Content-Type", "application/json")
	if c.cookie != nil {
		r.AddCookie(c.cookie)
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != want || strings.Contains(w.Body.String(), "private-marker") {
		c.t.Fatalf("%s %s status %d want %d or unsafe response", method, path, w.Code, want)
	}
	if method == "GET" && path == "/login" {
		c.cookie = w.Result().Cookies()[0]
		c.csrf = c.cookie.Value
	}
	if path == "/api/v1/auth/login" {
		for _, cookie := range w.Result().Cookies() {
			if cookie.MaxAge > 0 {
				c.cookie = cookie
			}
		}
		var out struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			c.t.Fatal(err)
		}
		c.csrf = out.Data.CSRF
	}
	return w.Body.String()
}

func loginUI(t *testing.T, role string) (*uiClient, *mockHost) {
	t.Helper()
	return loginWithScope(t, role, "allowed_hosts: [alpha, beta, cluster, offline, revoked],")
}

func loginWithScope(t *testing.T, role, scope string) (*uiClient, *mockHost) {
	t.Helper()
	m := &mockHost{notify: make(chan struct{}), created: make(chan api.InstancesPost, 1), saved: make(chan api.InstanceSnapshotsPost, 1)}
	m.progress.Store(31)
	socket := mockSocket(t, m.serve)
	forbidden := mockSocket(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error_code": 403, "error": "private-marker"})
	})
	hosts := []config.Host{}
	for _, id := range []string{"alpha", "beta", "cluster", "offline", "revoked", "private-marker"} {
		h := config.Host{ID: id, DisplayName: "Host " + id, Transport: "unix", UnixSocket: socket, DefaultProject: "lab", Mode: "standalone"}
		switch id {
		case "cluster":
			h.Mode = "cluster"
		case "offline":
			h.UnixSocket = filepath.Join(t.TempDir(), "absent")
		case "revoked":
			h.UnixSocket = forbidden
		case "beta":
			h.ReadOnly = true
		}
		hosts = append(hosts, h)
	}
	pool := incuspool.New(hosts, config.Options{})
	t.Cleanup(pool.Close)
	pass := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), 10)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "users.yaml")
	users := fmt.Sprintf("users:\n  - {id: alice, username: alice, role: %s, %s enabled: true, password_hash: '%s'}\n", role, scope, hash)
	if err := os.WriteFile(file, []byte(users), 0600); err != nil {
		t.Fatal(err)
	}
	access, err := auth.New(auth.Options{UsersFile: file, PublicOrigin: site, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	c := &uiClient{t: t}
	logger := audit.New(&c.audit)
	c.logger = logger
	c.h = handler(access, pool, logger, time.Minute, terminal.New(pool, access, logger, terminal.Limits{Idle: time.Minute, PerUser: 1}))
	c.request("GET", "/login", "", 200)
	c.request("POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":"alice","password":%q}`, pass), 200)
	return c, m
}

func TestDashboard(t *testing.T) {
	c, _ := loginUI(t, "viewer")
	for _, path := range []string{"/", "/api/v1/hosts"} {
		body := c.request("GET", path, "", 200)
		for _, want := range []string{"Host alpha", "Host beta", "Host cluster", "standalone", "cluster", "Offline", "Access denied (403)", "7.8.0"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %s in %s", want, path)
			}
		}
	}
	for _, path := range []string{"/hosts/cluster/instances", "/hosts/cluster/instances/web-01?project=lab", "/api/v1/hosts/cluster/instances", "/api/v1/hosts/cluster/instances/web-01"} {
		body := c.request("GET", path, "", 200)
		if !strings.Contains(body, "member-01") || !strings.Contains(body, "4GiB") || !strings.Contains(body, "web-01") {
			t.Fatal("missing instance data")
		}
	}
	c.request("GET", "/hosts/private-marker/instances", "", 403)
	c.request("GET", "/api/v1/hosts/cluster/instances/foreign", "", 403)
	c.request("GET", "/hosts/alpha/operations?project=other", "", 403)
	c.request("GET", "/api/v1/hosts/alpha/operations?project=lab&project=other", "", 400)
	body := c.request("GET", "/hosts/alpha/operations", "", 200)
	if strings.Contains(body, "data-cancel") || !strings.Contains(body, `translate="no">job-1`) {
		t.Fatal("viewer controls or translation")
	}
	c.request("POST", "/api/v1/hosts/alpha/operations/job-1/cancel", "", 403)
}

func TestOperationFeed(t *testing.T) {
	c, m := loginUI(t, "operator")
	server := httptest.NewServer(c.h)
	defer server.Close()
	path := "/hosts/alpha/operations?project=lab"
	body := c.request("GET", path, "", 200)
	if !strings.Contains(body, "31%") || !strings.Contains(body, `data-cancel="job-1"`) || strings.Contains(body, `data-cancel="job-2"`) {
		t.Fatal("progress or cancel controls")
	}
	headers := http.Header{"Origin": {site}, "Cookie": {c.cookie.Name + "=" + c.cookie.Value}}
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/events?host_id=alpha&project=lab", headers)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	for _, query := range []string{"host_id=private-marker", "host_id=alpha&project=other"} {
		denied, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/events?"+query, headers)
		if denied != nil {
			_ = denied.Close()
		}
		if err == nil || res == nil || res.StatusCode != 403 {
			t.Fatal("unauthorized stream")
		}
	}
	close(m.notify)
	_ = ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		_, b, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "private-marker") || strings.Contains(string(b), "lifecycle") {
			t.Fatal("foreign event")
		}
		if strings.Contains(string(b), `"type":"operation"`) {
			break
		}
	}
	if !strings.Contains(c.request("GET", path, "", 200), "78%") {
		t.Fatal("progress did not update")
	}
	cancel := "/api/v1/hosts/alpha/operations/job-1/cancel"
	token := c.csrf
	c.csrf = ""
	c.request("POST", cancel, "", 403)
	c.csrf = token
	c.request("POST", strings.Replace(cancel, "alpha", "beta", 1), "", 403)
	c.request("POST", cancel+"?project=other", "", 403)
	c.request("POST", strings.Replace(cancel, "job-1", "unknown", 1), "", 404)
	c.request("POST", strings.Replace(cancel, "job-1", "job-2", 1), "", 409)
	if m.canceled.Load() {
		t.Fatal("unauthorized cancellation")
	}
	c.request("POST", cancel, "", 204)
	if !m.canceled.Load() || !strings.Contains(c.audit.String(), `"action":"operation.cancel"`) || !strings.Contains(c.audit.String(), `"result":"authorized"`) {
		t.Fatal("dispatch or audit missing")
	}
}
