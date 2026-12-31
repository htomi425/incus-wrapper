package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const createBody = `{"name":"build-01","type":"virtual-machine","source":{"type":"image","server":"https://images.example.org","alias":"debian/13","mode":"pull","protocol":"simplestreams"},"profiles":["default"],"cpu":2,"memory_mib":2048,"disk_gib":20,"pool":"default","network":"incusbr0"}`
const apiHost = "/api/v1/hosts/alpha"
const list = "/hosts/alpha/instances"
const detail = list + "/web-01"

func TestCreateAndTrack(t *testing.T) {
	c, m := loginUI(t, "operator")
	wizard := c.request("GET", list+"/new", "", 200)
	if strings.Count(wizard, "<fieldset") != 5 || strings.Contains(wizard, "vendor/xterm") || strings.Contains(wizard, ">beta<") {
		t.Fatal("wizard steps or scope")
	}
	c.request("POST", "/api/v1/hosts/beta/instances", createBody, 403)
	c.request("POST", apiHost+"/instances", strings.Replace(createBody, "https:", "http:", 1), 400)
	c.request("POST", apiHost+"/instances", strings.Replace(createBody, `"cpu":2`, `"config":{}`, 1), 400)
	c.request("POST", apiHost+"/instances", strings.Replace(createBody, `"pool":"default"`, `"pool":""`, 1), 400)
	if len(m.created) != 0 {
		t.Fatal("invalid creation dispatched")
	}
	body := c.request("POST", apiHost+"/instances?project=lab", createBody, 202)
	if !strings.Contains(body, `"id":"job-1"`) || !strings.Contains(body, `"project":"lab"`) {
		t.Fatal("missing operation")
	}
	req := <-m.created
	if req.Name != "build-01" || req.Type != "virtual-machine" || req.Source.Alias != "debian/13" || req.Source.Mode != "pull" || req.Config["limits.cpu"] != "2" || req.Config["limits.memory"] != "2048MiB" || req.Devices["disk0"]["size"] != "20GiB" || req.Devices["lan0"]["network"] != "incusbr0" || len(req.Profiles) != 1 {
		t.Fatal("incorrect upstream settings")
	}
	path := apiHost + "/operations/job-1"
	c.request("GET", path+"?project=other", "", 403)
	if !strings.Contains(c.request("GET", path, "", 200), `"progress":31`) {
		t.Fatal("progress")
	}
	m.finished.Store(true)
	if !strings.Contains(c.request("GET", path, "", 200), `"status_code":200`) {
		t.Fatal("completion")
	}
	log := c.audit.String()
	for _, want := range []string{`"action":"instance.create"`, `"result":"authorized"`, `"result":"accepted"`, `"operation_id":"job-1"`} {
		if !strings.Contains(log, want) {
			t.Fatal("missing audit field")
		}
	}
	if strings.Contains(log, "images.example.org") || strings.Contains(log, "private-marker") {
		t.Fatal("unsafe log")
	}
}

func TestDetailActions(t *testing.T) {
	c, m := loginUI(t, "operator")
	page := c.request("GET", detail, "", 200)
	for _, want := range []string{`data-action="force-stop"`, `class="btn warning"`, `data-snapshot="before-change"`, `target="_blank"`, `data-action="restore"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.Contains(page, `data-action="delete"`) {
		t.Fatal("operator delete button")
	}
	c.request("POST", apiHost+"/confirm-tokens", `{"target":"alpha/web-01","snapshot":"before-change","action":"snapshot.delete"}`, 403)
	c.request("POST", apiHost+"/instances/web-01/snapshots", `{"name":"checkpoint"}`, 202)
	if (<-m.saved).Name != "checkpoint" {
		t.Fatal("wrong snapshot")
	}
	if !strings.Contains(c.request("GET", apiHost+"/instances/web-01/snapshots", "", 200), "before-change") {
		t.Fatal("snapshot list")
	}
	c.request("GET", "/hosts/beta/instances/web-01/terminal", "", 403)
	c.request("GET", detail+"/terminal?project=other", "", 403)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", site+detail+"/terminal", nil)
	r.AddCookie(c.cookie)
	c.h.ServeHTTP(w, r)
	csp := w.Header().Get("Content-Security-Policy")
	_, after, ok := strings.Cut(csp, "'nonce-")
	nonce, _, _ := strings.Cut(after, "'")
	if !ok || nonce == "" || !strings.Contains(w.Body.String(), `nonce="`+nonce+`"`) || strings.Contains(csp, "unsafe-inline") || !strings.Contains(w.Body.String(), "vendor/xterm.js") {
		t.Fatal("terminal asset or CSP")
	}
	for _, asset := range []string{"vendor/xterm.css", "vendor/xterm.js", "vendor/addon-fit.js", "terminal.js", "workflows.js"} {
		c.request("GET", "/assets/"+asset, "", 200)
	}
}

func TestViewerAndAdmin(t *testing.T) {
	c, _ := loginUI(t, "viewer")
	c.request("GET", list+"/new", "", 403)
	c.request("GET", detail+"/terminal", "", 403)
	c.request("POST", apiHost+"/instances", createBody, 403)
	c.request("POST", apiHost+"/instances/web-01/snapshots", `{"name":"test"}`, 403)
	body := c.request("GET", detail, "", 200)
	if strings.Contains(body, "data-action=") || !strings.Contains(body, "before-change") {
		t.Fatal("viewer policy")
	}
	admin, m := loginUI(t, "admin")
	running := admin.request("GET", detail, "", 200)
	if strings.Count(running, `data-action="delete"`) != 2 || !strings.Contains(running, `data-action="delete" disabled`) {
		t.Fatal("missing guarded deletes")
	}

	for _, tc := range []struct {
		state                         int32
		stop, restart, start, blocked bool
	}{
		{113, true, true, false, true}, {110, true, false, false, true}, {102, false, false, true, false}, {112, false, false, false, false},
	} {
		m.state.Store(tc.state)
		page := admin.request("GET", detail, "", 200)
		for token, want := range map[string]bool{`data-action="stop"`: tc.stop, `data-action="force-stop"`: tc.stop, `data-action="restart"`: tc.restart, `Open terminal`: tc.restart, `data-action="start"`: tc.start, `data-action="delete" disabled`: tc.blocked} {
			if strings.Contains(page, token) != want {
				t.Errorf("state %d: %s", tc.state, token)
			}
		}
	}
}
