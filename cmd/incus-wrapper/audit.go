package main

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
)

type auditView struct {
	audit.Page
	Filter                   audit.Filter
	Start, End, Newer, Older string
}

func auditParams(raw string) (auditView, bool) {
	var a auditView
	q, err := url.ParseQuery(raw)
	if err != nil {
		return a, false
	}
	for key, values := range q {
		if len(values) != 1 {
			return a, false
		}
		switch key {
		case "host", "host_id", "actor", "action", "risk", "result", "from", "until", "page":
		default:
			return a, false
		}
	}
	if q.Has("host") && q.Has("host_id") {
		return a, false
	}
	a.Filter = audit.Filter{Host: q.Get("host"), Actor: q.Get("actor"), Action: q.Get("action"), Risk: q.Get("risk"), Result: q.Get("result")}
	if q.Has("host_id") {
		a.Filter.Host = q.Get("host_id")
	}
	a.Start, a.End = q.Get("from"), q.Get("until")
	if a.Start != "" {
		a.Filter.From, err = time.Parse(time.DateOnly, a.Start)
		if err != nil {
			return a, false
		}
	}
	if a.End != "" {
		a.Filter.Until, err = time.Parse(time.DateOnly, a.End)
		if err != nil || !a.Filter.Until.After(a.Filter.From) {
			return a, false
		}
	}
	a.Number = 1
	if q.Has("page") {
		a.Number, err = strconv.Atoi(q.Get("page"))
		if err != nil || a.Number < 1 || a.Number > audit.MaxPage {
			return a, false
		}
	}
	if a.Number > 1 {
		q.Set("page", strconv.Itoa(a.Number-1))
		a.Newer = "/audit?" + q.Encode()
	}
	if a.Number < audit.MaxPage {
		q.Set("page", strconv.Itoa(a.Number+1))
		a.Older = "/audit?" + q.Encode()
	}
	return a, true
}

func (d *dashboard) auditLog(w http.ResponseWriter, r *http.Request) {
	user := auth.Current(r)
	a, ok := auditParams(r.URL.RawQuery)
	status, code, message := 400, "invalid_audit_filter", "Check the filters and date range."
	if ok {
		allows := func(host string) bool {
			// Only an unrestricted admin can see a record whose host is unknown.
			if host == "" || host == audit.Omitted {
				return user.AllowedHosts == nil
			}
			return user.AllowsHost(host)
		}
		page, err := d.logger.ReadPage(r.Context(), allows, a.Filter, a.Number)
		if err == nil {
			if r.URL.Path == "/api/v1/audit" {
				writeData(w, page)
				return
			}
			a.Page = page
			d.render(w, "dashboard.html", view{User: user, Screen: "audit", Audit: a})
			return
		}
		status, code, message = 503, "audit_unavailable", "Audit records could not be read."
	}
	if r.URL.Path == "/api/v1/audit" {
		httpapi.Reject(w, status, code)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	d.render(w, "dashboard.html", view{User: user, Screen: "audit", Problem: message})
}
