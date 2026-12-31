package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Literal upstream fixtures exercise SDK decoding independently of Go types.
var inventoryFixtures = map[string]string{
	"/1.0/images":        `[{"fingerprint":"012abc","project":"lab","type":"container","architecture":"x86_64","size":4194304,"aliases":[{"name":"base/edge","description":"private-marker"}],"properties":{"user.data":"private-marker"},"locations":["node-a"]},{"fingerprint":"private-marker","project":"other","locations":["node-a"]}]`,
	"/1.0/profiles":      `[{"name":"small","description":"2 cores","project":"lab","config":{"user.user-data":"private-marker"},"devices":{"root":{"type":"disk","source":"private-marker"}}},{"name":"private-marker","project":"other"}]`,
	"/1.0/networks":      `[{"name":"br0","type":"bridge","managed":true,"status":"Created","locations":["node-a"],"config":{"user.secret":"private-marker"},"used_by":["private-marker"]},{"name":"private-marker","project":"other","locations":["node-a"]}]`,
	"/1.0/storage-pools": `[{"name":"local","driver":"zfs","status":"Created","locations":["node-a"],"config":{"source":"private-marker"},"used_by":["private-marker"]}]`,
}

func serveInventory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Method != "GET" || q.Get("recursion") != "1" || q.Has("all-projects") {
		w.WriteHeader(400)
		return
	}
	data := inventoryFixtures[r.URL.Path]
	switch q.Get("project") {
	case "lab":
	case "dev":
		data = "[]"
	default:
		w.WriteHeader(403)
		return
	}
	if r.URL.Path == "/1.0/networks" && q.Get("target") == "node-b" {
		data = `[{"name":"eth9","type":"physical","managed":false}]`
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "sync", "status": "Success", "status_code": 200, "metadata": json.RawMessage(data),
	})
}

func TestResourceContracts(t *testing.T) {
	c, _ := loginUI(t, "viewer")
	for _, tt := range []struct{ kind, marker, want string }{
		{"images", "base/edge", `[{"fingerprint":"012abc","aliases":["base/edge"],"type":"container","architecture":"x86_64","size":4194304,"locations":["node-a"]}]`},
		{"profiles", "small", `[{"name":"small","description":"2 cores","devices":1}]`},
		{"networks", "br0", `[{"name":"br0","type":"bridge","managed":true,"status":"Created","locations":["node-a"]}]`},
		{"storage-pools", "local", `[{"name":"local","driver":"zfs","status":"Created","locations":["node-a"]}]`},
		{"projects", "Current", `["dev","lab"]`},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			body := c.request("GET", "/api/v1/hosts/alpha/"+tt.kind+"?project=lab", "", 200)
			var got, want any
			if json.Unmarshal([]byte(body), &got) != nil || json.Unmarshal([]byte(`{"data":`+tt.want+`}`), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("unexpected contract %s", body)
			}
			page := c.request("GET", "/hosts/beta/resources/"+tt.kind, "", 200)
			if !strings.Contains(page, tt.marker) || !strings.Contains(page, "</html>") || strings.Contains(page, `name="target"`) {
				t.Errorf("incomplete standalone view for %s", tt.kind)
			}
			if tt.kind != "projects" {
				empty := c.request("GET", "/hosts/alpha/resources/"+tt.kind+"?project=dev", "", 200)
				if !strings.Contains(empty, "No resources in this selection") {
					t.Error("expected empty project")
				}
			}
		})
	}
}

func TestMemberSelection(t *testing.T) {
	c, _ := loginUI(t, "viewer")
	const base = "/api/v1/hosts/cluster/"
	for _, kind := range []string{"images", "storage-pools", "networks"} {
		page := c.request("GET", "/hosts/cluster/resources/"+kind+"?project=lab&target=node-a", "", 200)
		if !strings.Contains(page, `value="node-a" selected`) || !strings.Contains(page, `data-search=`) {
			t.Errorf("missing target or row for %s", kind)
		}
		body := c.request("GET", base+kind+"?target=node-b", "", 200)
		if kind == "networks" {
			if !strings.Contains(body, "eth9") || strings.Contains(body, "br0") {
				t.Error("target not forwarded")
			}
		} else if strings.TrimSpace(body) != `{"data":[]}` {
			t.Error("expected empty locations match")
		}
	}
	for _, path := range []string{"profiles?target=node-a", "projects?target=node-a", "images?target=missing", "networks?target=node-a&target=node-b"} {
		c.request("GET", base+path, "", 400)
	}
	c.request("GET", "/hosts/alpha/resources/networks?target=node-a", "", 400)
}

func TestResourceIsolation(t *testing.T) {
	c, _ := loginUI(t, "viewer")
	c.request("GET", "/hosts/offline/resources/images", "", 502)
	c.request("GET", "/hosts/revoked/resources/profiles", "", 403)
	c.request("GET", "/hosts/private-marker/resources/projects", "", 403)
	c.request("GET", "/api/v1/hosts/cluster/projects?project=other", "", 403)
	c.request("GET", "/hosts/cluster/resources/images?project=other", "", 403)
	c.request("GET", "/hosts/alpha/resources/networks?all-projects=true", "", 400)
	page := c.request("GET", "/hosts/alpha/resources/networks", "", 200)
	if !strings.Contains(page, "br0") {
		t.Error("healthy host unavailable")
	}
}
