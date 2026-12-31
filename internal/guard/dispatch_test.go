package guard

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	"github.com/lxc/incus/v7/shared/api"
)

func TestProjectDispatch(t *testing.T) {
	var subscribed, deleted atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := api.ResponseRaw{Type: api.SyncResponse, Metadata: []string{}}
		switch r.URL.Path {
		case "/":
			response.Metadata = []string{"/1.0"}
		case "/1.0":
			response.Metadata = map[string]any{"auth": "trusted", "api_extensions": []string{"projects"}}
		case "/1.0/projects/other":
			response.Metadata = map[string]string{"name": "other"}
		case "/1.0/events":
			if r.URL.Query().Get("project") != "other" {
				t.Error("wrong subscription project")
			}
			up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return len(r.Header.Values("Origin")) == 0 }}
			subscribed.Store(true)
			conn, err := up.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			_, _, _ = conn.ReadMessage()
			return
		case "/1.0/operations":
			response.Metadata = map[string]any{}
		case "/1.0/instances/app":
			if r.Method != "DELETE" || !subscribed.Load() || r.URL.Query().Get("project") != "other" {
				t.Error("wrong dispatch")
			}
			deleted.Store(true)
			response.Type = api.AsyncResponse
			response.Metadata = api.Operation{ID: "test-op", StatusCode: api.Running, Metadata: map[string]any{"fds": "sentinel"}}
			w.WriteHeader(202)
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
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
	defer srv.Close()
	pool := incuspool.New([]config.Host{{ID: "a", Transport: "unix", UnixSocket: socket}}, config.Options{})
	defer pool.Close()
	f := setup(t, false)
	f.guard.pool = pool
	f.guard.execute = f.guard.dispatch
	c := f.login("admin")
	w := c.request("POST", issuePath+"?project=other", issueBody, 200)
	var token struct {
		Data struct {
			Token string `json:"confirm_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	c.request("DELETE", path+"?project=other", confirm(token.Data.Token, "a/app"), 202)
	if !deleted.Load() {
		t.Fatal("no mutation")
	}
}
