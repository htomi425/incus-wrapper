package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/htomi425/incus-wrapper/internal/audit"
)

func TestAuditRBAC(t *testing.T) {
	for _, role := range []string{"viewer", "operator"} {
		c, _ := loginUI(t, role)
		if strings.Contains(c.request("GET", "/", "", 200), `href="/audit"`) {
			t.Errorf("audit link visible for %s", role)
		}
		for _, path := range []string{"/audit", "/api/v1/audit"} {
			c.request("GET", path, "", 403)
		}
	}
}

func TestAuditFilters(t *testing.T) {
	c, _ := loginUI(t, "admin")
	for _, r := range []audit.Record{
		{HostID: "alpha", Actor: "ops", Action: "instance.delete", Risk: "critical", Result: "denied", RequestID: "event-one", Target: "<script>alert(1)</script>"},
		{HostID: "beta", Actor: "other", Action: "instance.start", Risk: "medium", Result: "accepted", RequestID: "event-two"},
		{HostID: strings.Repeat("a", 20000), Action: "instance.delete", RequestID: "private-marker"},
		{HostID: "hidden", Actor: "ops", Action: "instance.delete", Risk: "critical", Result: "denied", RequestID: "private-marker"},
	} {
		if err := c.logger.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(c.request("GET", "/", "", 200), `href="/audit"`) {
		t.Error("missing admin navigation")
	}
	c.request("GET", "/api/v1/audit", "", 200)
	for _, q := range []string{"host=alpha", "actor=ops", "action=instance.delete", "risk=critical", "result=denied", "host_id=alpha&actor=ops&action=instance.delete&risk=critical&result=denied&from=2000-01-01&until=2100-01-01"} {
		page := c.request("GET", "/audit?"+q, "", 200)
		if !strings.Contains(page, "event-one") || strings.Contains(page, "event-two") || strings.Contains(page, "<script>alert") || !strings.Contains(page, "</html>") {
			t.Errorf("bad rendered filter %s", q)
		}
		var body struct {
			Data audit.Page `json:"data"`
		}
		raw := c.request("GET", "/api/v1/audit?"+q, "", 200)
		if json.Unmarshal([]byte(raw), &body) != nil || len(body.Data.Records) != 1 || body.Data.Records[0].RequestID != "event-one" {
			t.Errorf("bad API filter %s", q)
		}
	}
	for _, q := range []string{"actor=ops&host=beta", "host=hidden", "until=2000-01-01", "from=2100-01-01", "page=2"} {
		if !strings.Contains(c.request("GET", "/audit?"+q, "", 200), "No matching events") {
			t.Errorf("expected empty result %s", q)
		}
	}
	for _, q := range []string{"host=alpha&host=beta", "from=invalid", "until=2001-01-01&from=2002-01-01", "page=0", "actor=ops&actor=other"} {
		c.request("GET", "/api/v1/audit?"+q, "", 400)
	}
	c.request("GET", "/audit?page=-1", "", 400)
}

func TestAuditPageLinks(t *testing.T) {
	c, _ := loginUI(t, "admin")
	for i := 0; i <= audit.PageSize; i++ {
		id := "newer-record"
		if i == 0 {
			id = "oldest-record"
		}
		if err := c.logger.Write(audit.Record{HostID: "alpha", Action: "instance.stop", RequestID: id}); err != nil {
			t.Fatal(err)
		}
	}
	first := c.request("GET", "/audit?host=alpha&action=instance.stop", "", 200)
	if !strings.Contains(first, `href="/audit?action=instance.stop&amp;host=alpha&amp;page=2"`) || strings.Contains(first, "oldest-record") {
		t.Error("missing filtered next page link or incorrect page boundary")
	}
	second := c.request("GET", "/audit?action=instance.stop&host=alpha&page=2", "", 200)
	if !strings.Contains(second, "oldest-record") || strings.Contains(second, "newer-record") || !strings.Contains(second, ">Newer</a>") {
		t.Error("incorrect last page")
	}
}

func TestGlobalAuditVisibility(t *testing.T) {
	for _, scope := range []string{"", "allowed_hosts: [alpha],", "allowed_hosts: [],"} {
		c, _ := loginWithScope(t, "admin", scope)
		if err := c.logger.Write(audit.Record{HostID: audit.Omitted, Action: "global-event"}); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/audit", "/api/v1/audit"} {
			body := c.request("GET", path, "", 200)
			for _, action := range []string{"auth.login", "global-event"} {
				if strings.Contains(body, action) != (scope == "") {
					t.Errorf("unexpected %s visibility for %q on %s", action, scope, path)
				}
			}
		}
	}
}
