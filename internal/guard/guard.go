// Package guard authorizes destructive actions before dispatch to Incus.
package guard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
)

const (
	deleteInstance  = "instance.delete"
	deleteSnapshot  = "snapshot.delete"
	restoreSnapshot = "snapshot.restore"
	forceStop       = "instance.force-stop"
)

type Guard struct {
	pool    *incuspool.Pool
	access  *auth.Service
	audit   *audit.Logger
	tokens  tokens
	execute func(context.Context, binding) (incuspool.Operation, error)
}

func New(pool *incuspool.Pool, access *auth.Service, logger *audit.Logger, ttl time.Duration) *Guard {
	g := &Guard{pool: pool, access: access, audit: logger, tokens: tokens{entries: make(map[[32]byte]confirmation), now: time.Now, ttl: ttl}}
	g.execute = g.dispatch
	return g
}

const base = "/api/v1/hosts/{host}"
const instance = base + "/instances/{name}"
const snapshot = instance + "/snapshots/{snapshot}"

// Register only behind the authenticated, CSRF-protected router.
func (g *Guard) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST "+base+"/instances", g.create(false))
	mux.HandleFunc("POST "+instance+"/snapshots", g.create(true))
	mux.HandleFunc("POST "+base+"/confirm-tokens", g.issue)
	mux.HandleFunc("DELETE "+instance, g.run(deleteInstance))
	mux.HandleFunc("DELETE "+snapshot, g.run(deleteSnapshot))
	mux.HandleFunc("POST "+snapshot+"/restore", g.run(restoreSnapshot))
	mux.HandleFunc("POST "+instance+"/state", g.run("state"))
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func deny(w http.ResponseWriter, rec *audit.Record, status int, code string) {
	rec.Error = code
	httpapi.Reject(w, status, code)
}

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
		log.Print("cannot send guard response")
	}
}

func segment(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.ContainsAny(s, "/\\\x00\r\n") && strings.TrimSpace(s) == s
}

// authorize applies identical policy at issuance and execution. Neither the
// risk classification nor the actor comes from the request body.
func (g *Guard) authorize(w http.ResponseWriter, r *http.Request, b *binding, issue bool) bool {
	rec := audit.From(r)
	user := auth.Current(r)
	b.actor = user.ID
	b.host = r.PathValue("host")
	info, ok := g.pool.Host(b.host)
	if !ok {
		deny(w, rec, 404, "unknown_host")
		return false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	b.project = info.DefaultProject
	if q.Has("project") {
		b.project = q.Get("project")
	}
	name, ok := strings.CutPrefix(b.target, b.host+"/")
	isSnapshot := b.action == deleteSnapshot || b.action == restoreSnapshot || b.action == createSnapshot
	if err != nil || q.Has("all-projects") || len(q["project"]) > 1 || !segment(b.project) || b.host == "" || !ok || !segment(name) || (isSnapshot && !segment(b.snapshot)) || (!isSnapshot && b.snapshot != "") {
		deny(w, rec, 400, "invalid_target")
		return false
	}
	switch b.action {
	case deleteInstance, deleteSnapshot:
		rec.Risk = "critical"
	case restoreSnapshot, forceStop, createInstance, createSnapshot:
		rec.Risk = "high"
	case "instance.start", "instance.stop", "instance.restart":
		rec.Risk = "medium"
	default:
		deny(w, rec, 400, "invalid_action")
		return false
	}
	rec.HostID = b.host
	rec.Project = b.project
	rec.Target = b.target
	if isSnapshot {
		rec.Target += "/" + b.snapshot
	}
	rec.Action = b.action
	if issue {
		rec.Action = "confirm." + b.action
		if rec.Risk != "critical" {
			deny(w, rec, 400, "invalid_action")
			return false
		}
	}
	if !user.AllowsHost(b.host) || (user.Role != auth.Operator && user.Role != auth.Admin) || (rec.Risk == "critical" && !g.access.CanDeleteInstance(user)) {
		deny(w, rec, 403, "action_denied")
		return false
	}
	if info.ReadOnly && (rec.Risk == "high" || rec.Risk == "critical") {
		deny(w, rec, 403, "host_read_only")
		return false
	}
	return true
}

func (g *Guard) issue(w http.ResponseWriter, r *http.Request) {
	rec := audit.From(r)
	var input struct {
		Action   string `json:"action"`
		Target   string `json:"target"`
		Snapshot string `json:"snapshot"`
	}
	if !decode(w, r, &input) {
		deny(w, rec, 400, "invalid_request")
		return
	}
	b := binding{action: input.Action, target: input.Target, snapshot: input.Snapshot}
	if !g.authorize(w, r, &b, true) {
		return
	}
	value, expires := g.tokens.issue(b)
	if value == "" {
		deny(w, rec, 429, "confirmation_limit")
		return
	}
	reply(w, 200, map[string]any{"confirm_token": value, "expires_at": expires})
}

func (g *Guard) run(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := audit.From(r)
		b := binding{action: action, target: r.PathValue("host") + "/" + r.PathValue("name"), snapshot: r.PathValue("snapshot")}
		if action == "state" {
			var state struct {
				Action string `json:"action"`
				Force  bool   `json:"force"`
			}
			if !decode(w, r, &state) {
				deny(w, rec, 400, "invalid_request")
				return
			}
			switch state.Action {
			case "stop", "force-stop":
				if state.Force || state.Action == "force-stop" {
					b.action = forceStop
				} else {
					b.action = "instance.stop"
				}
			case "start", "restart":
				if state.Force {
					deny(w, rec, 400, "invalid_force")
					return
				}
				b.action = "instance." + state.Action
			default:
				deny(w, rec, 400, "invalid_action")
				return
			}
		}
		if !g.authorize(w, r, &b, false) {
			return
		}
		if rec.Risk == "critical" {
			var input struct {
				Token  string `json:"confirm_token"`
				Target string `json:"confirm_target"`
			}
			if !decode(w, r, &input) || input.Target != b.target {
				deny(w, rec, 400, "confirm_target_mismatch")
				return
			}
			if !g.tokens.consume(input.Token, b) {
				deny(w, rec, 403, "invalid_confirmation")
				return
			}
			rec.Confirmed = true
		}
		g.submit(w, r, b, g.execute)
	}
}

func (g *Guard) submit(w http.ResponseWriter, r *http.Request, b binding, execute func(context.Context, binding) (incuspool.Operation, error)) {
	rec := audit.From(r)
	// Persist intent before crossing the irreversible boundary. Never retry a
	// mutation just because the final audit write or HTTP response failed.
	intent := *rec
	intent.Result = "authorized"
	if err := g.audit.Write(intent); err != nil {
		deny(w, rec, 503, "audit_unavailable")
		return
	}
	op, err := execute(r.Context(), b)
	if err != nil {
		var problem *incuspool.Error
		if !errors.As(incuspool.Normalize(err), &problem) {
			deny(w, rec, 502, "incus_error")
			return
		}
		rec.Error = problem.Code
		httpapi.WriteError(w, problem)
		return
	}
	rec.OperationID = op.ID
	reply(w, 202, map[string]any{"operation": op, "host_id": b.host, "project": b.project})
}
