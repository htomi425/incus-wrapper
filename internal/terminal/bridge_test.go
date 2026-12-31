package terminal

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lxc/incus/v7/shared/api"
)

// Exercise the real v7 client, including its data and control callbacks.
func daemon(t *testing.T, kind, secret, end string, resized chan struct{}) http.HandlerFunc {
	var subscribed atomic.Bool
	controlClosed := make(chan struct{})
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	return func(w http.ResponseWriter, r *http.Request) {
		response := api.ResponseRaw{Type: api.SyncResponse, Metadata: []string{}}
		switch r.URL.Path {
		case "/":
			response.Metadata = []string{"/1.0"}
		case "/1.0":
			response.Metadata = map[string]any{"auth": "trusted", "api_extensions": []string{"instances", "projects", "console"}}
		case "/1.0/projects/lab":
			response.Metadata = map[string]string{"name": "lab"}
		case "/1.0/operations":
			response.Metadata = map[string]any{}
		case "/1.0/events", "/1.0/operations/test-op/websocket":
			events := r.URL.Path == "/1.0/events"
			if events {
				if r.URL.Query().Get("project") != "lab" {
					t.Error("wrong event project")
				}
				subscribed.Store(true)
			}
			up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return len(r.Header.Values("Origin")) == 0 }}
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = c.Close() }()
			if events {
				_, _, _ = c.ReadMessage()
				return
			}
			switch r.URL.Query().Get("secret") {
			case secret + "-control":
				var msg api.InstanceExecControl
				if c.ReadJSON(&msg) != nil || msg.Command != "window-resize" || msg.Args["width"] != "120" || msg.Args["height"] != "32" {
					t.Error("unexpected resize")
					return
				}
				if end == "exec_ended" {
					_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
					_, _, _ = c.ReadMessage()
					close(controlClosed)
				}
				close(resized)
			case secret + "-data":
				mt, b, err := c.ReadMessage()
				if err != nil || mt != websocket.BinaryMessage || string(b) != "input" {
					t.Error("unexpected stdin")
					return
				}
				if err := c.WriteMessage(websocket.BinaryMessage, []byte("output")); err != nil {
					t.Error(err)
				}
				switch end {
				case "closed":
					<-unblock
					return
				case "exec_ended":
					select {
					case <-controlClosed:
					case <-unblock:
						return
					}
					if _, _, err := c.ReadMessage(); err != nil {
						return
					}
					_ = c.WriteMessage(websocket.BinaryMessage, []byte("last"))
					return
				}
			default:
				t.Error("missing channel secret")
			}
			_, _, _ = c.ReadMessage()
			return
		case "/1.0/instances/app/" + kind:
			if !subscribed.Load() || r.Method != "POST" || r.URL.Query().Get("project") != "lab" {
				t.Error("wrong operation scope")
			}
			var post struct {
				Type        string
				Interactive bool
				Wait        bool `json:"wait-for-websocket"`
			}
			if json.NewDecoder(r.Body).Decode(&post) != nil || (kind == "exec" && (!post.Interactive || !post.Wait)) || (kind == "console" && post.Type != "console") {
				t.Error("unexpected request")
			}
			response.Type = api.AsyncResponse
			response.Metadata = api.Operation{ID: "test-op", StatusCode: api.Running, Metadata: map[string]any{"fds": map[string]string{"0": secret + "-data", "control": secret + "-control"}}}
			w.WriteHeader(202)
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}
}

func unixServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "mock.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return socket
}

func TestProxy(t *testing.T) {
	for _, tc := range []struct{ kind, end string }{{"exec", "closed"}, {"console", "idle_timeout"}, {"exec", "access_revoked"}, {"exec", "canceled"}, {"exec", "exec_ended"}} {
		t.Run(tc.end, func(t *testing.T) {
			secret := rand.Text()
			resized := make(chan struct{})
			idle := time.Minute
			if tc.end == "idle_timeout" {
				idle = time.Second
			}
			f := setup(t, unixServer(t, daemon(t, tc.kind, secret, tc.end, resized)), idle)
			body := `{"type":"` + tc.kind + `"}`
			w := f.request("POST", endpoint, body, 200)
			var response struct {
				Data struct {
					ID      string    `json:"session_id"`
					Expires time.Time `json:"expires_at"`
				}
			}
			if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Data.ID == "" || response.Data.Expires.IsZero() || strings.Contains(w.Body.String(), secret) {
				t.Fatal("bad ticket response")
			}
			id := response.Data.ID
			f.dial(id, "https://other.example.org", 403)
			f.dial(id+"?project=other", origin, 400)
			c := f.dial(id, origin, 101)
			f.dial(id, origin, 403)
			f.request("POST", endpoint, body, 429)
			if err := c.WriteMessage(websocket.BinaryMessage, []byte("input")); err != nil {
				t.Fatal(err)
			}
			mt, b, err := c.ReadMessage()
			if err != nil || mt != websocket.BinaryMessage || string(b) != "output" {
				t.Fatalf("unexpected PTY output: %v", err)
			}
			if err := c.WriteJSON(control{Type: "resize", Cols: 120, Rows: 32}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-resized:
			case <-time.After(3 * time.Second):
				t.Fatal("no resize")
			}
			switch tc.end {
			case "canceled":
				f.stop()
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				if err := f.service.Drain(ctx); err != nil {
					t.Fatal(err)
				}
			case "exec_ended":
				for range 2 {
					if err := c.WriteJSON(control{Type: "resize", Cols: 90, Rows: 30}); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.WriteMessage(websocket.BinaryMessage, []byte("continue")); err != nil {
					t.Fatal(err)
				}
				if _, b, err := c.ReadMessage(); err != nil || string(b) != "last" {
					t.Fatal("lost final output")
				}
			case "closed":
				// Fill the Unix socket while the daemon is not reading stdin.
				for range 12 {
					if err := c.WriteMessage(websocket.BinaryMessage, make([]byte, 64<<10)); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.WriteJSON(control{Type: "close"}); err != nil {
					t.Fatal(err)
				}
			case "access_revoked":
				f.request("POST", "/api/v1/auth/logout", "", 204)
			}
			if _, _, err := c.ReadMessage(); err == nil {
				t.Fatal("unexpected frame")
			}
			if tc.end == "closed" {
				deadline := time.Now().Add(time.Second)
				for {
					f.service.mu.Lock()
					released := len(f.service.active) == 0
					f.service.mu.Unlock()
					if released {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("slot held after close")
					}
					time.Sleep(time.Millisecond)
				}
			}
			log := f.log.String()
			for _, want := range []string{"instance." + tc.kind + ".start", "instance." + tc.kind + ".end", tc.end, `"project":"lab"`, `"target":"a/app"`} {
				if !strings.Contains(log, want) {
					t.Fatalf("missing audit %s", want)
				}
			}
			for _, deny := range []string{secret, id, "fds", "input", "output"} {
				if strings.Contains(log, deny) {
					t.Fatal("sensitive audit content")
				}
			}
		})
	}
}

func TestTypeAheadBeforeAttach(t *testing.T) {
	input := make(chan []byte, 1)
	p := stream{resize: make(chan control, 1)}
	for i := range uint16(120) {
		if !queueInput(input, []byte{byte(i)}) {
			t.Fatal("short burst rejected")
		}
		p.queueResize(control{Type: "resize", Cols: i + 1, Rows: 24})
	}
	if msg := <-p.resize; msg.Cols != 120 || msg.Rows != 24 {
		t.Fatal("stale dimensions")
	}
	data := <-input
	if len(data) != 120 {
		t.Fatal("lost input")
	}
	for i, b := range data {
		if int(b) != i {
			t.Fatal("reordered bytes")
		}
	}
	for range 16 {
		if !queueInput(input, make([]byte, 64<<10)) {
			t.Fatal("premature overflow")
		}
	}
	if queueInput(input, []byte{1}) {
		t.Fatal("input over byte limit")
	}
}

func TestCancelLookup(t *testing.T) {
	for _, stage := range []string{"/", "/1.0/projects/lab", "queued"} {
		t.Run(stage, func(t *testing.T) {
			started := make(chan struct{}, 1)
			unblock := make(chan struct{})
			socket := unixServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == stage || stage == "queued" {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-unblock:
					case <-r.Context().Done():
					}
					return
				}
				var data any = []string{"/1.0"}
				if r.URL.Path == "/1.0" {
					data = map[string]any{"auth": "trusted", "api_extensions": []string{"projects"}}
				}
				_ = json.NewEncoder(w).Encode(api.ResponseRaw{Type: api.SyncResponse, Metadata: data})
			})
			f := setup(t, socket, time.Minute)
			defer close(unblock)
			waitForLookup := func() {
				t.Helper()
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					t.Fatal("lookup did not reach host")
				}
			}
			if stage == "queued" {
				// A pool-owned initialization already holds the host lock.
				go func() { _, _, _ = f.service.pool.Get("a") }()
				waitForLookup()
			}
			id, _ := f.service.reserve(ticket{actor: "alice", host: "a", project: "lab", kind: "exec", name: "app"})
			c := f.dial(id, origin, 101)
			if stage != "queued" {
				waitForLookup()
			}
			if err := c.WriteJSON(control{Type: "close"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := f.service.Drain(ctx); err != nil {
				t.Fatal("slot held by canceled lookup")
			}
			log := f.log.String()
			if !strings.Contains(log, `"action":"instance.exec.end"`) || !strings.Contains(log, `"result":"closed"`) {
				t.Fatal("missing terminal end audit")
			}
		})
	}
}

func TestHoldSlotAfterDispatch(t *testing.T) {
	upstream := daemon(t, "exec", rand.Text(), "", make(chan struct{}))
	dialing := make(chan struct{}, 2)
	release := make(chan struct{})
	socket := unixServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1.0/operations/test-op/websocket" {
			dialing <- struct{}{}
			<-release
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		upstream(w, r)
	})
	f := setup(t, socket, time.Minute)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	id, _ := f.service.reserve(ticket{actor: "alice", host: "a", project: "lab", kind: "exec", name: "app"})
	f.dial(id, origin, 101)
	select {
	case <-dialing:
	case <-time.After(3 * time.Second):
		t.Fatal("exec not dispatched")
	}
	f.stop()
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if f.service.Drain(short) != context.DeadlineExceeded || strings.Contains(f.log.String(), "instance.exec.end") {
		t.Fatal("released slot before SDK handshake returned")
	}
	close(release)
	ctx, done := context.WithTimeout(t.Context(), time.Second)
	defer done()
	if f.service.Drain(ctx) != nil || !strings.Contains(f.log.String(), "instance.exec.end") {
		t.Fatal("did not drain after handshake")
	}
}
