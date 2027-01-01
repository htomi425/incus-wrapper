package auth

import (
	"github.com/htomi425/incus-wrapper/internal/audit"
	"net/http"
)

// Bind policy to the same route patterns that extract host IDs. Every new
// protected route needs an explicit grant. Host lists must filter by AllowsHost.
func (s *Service) routes(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		send(w, 200, map[string]any{"data": r.Context().Value(sessionKey{})})
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		s.store.revoke(readCookie(r, sessionCookie))
		cookie(w, sessionCookie, "", -1)
		w.WriteHeader(204)
	})
	grant := func(pattern string, minRole Role) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			u := Current(r)
			if rec := audit.From(r); rec != nil {
				rec.HostID = r.PathValue("host")
				rec.Action = pattern
				rec.Project = r.URL.Query().Get("project")
				name := r.PathValue("name")
				if name != "" {
					rec.Target = rec.HostID + "/" + name
				}
				if snap := r.PathValue("snapshot"); snap != "" {
					rec.Target += "/" + snap
				}
				switch pattern {
				case "DELETE /api/v1/hosts/{host}/instances/{name}":
					rec.Action, rec.Risk = "instance.delete", "critical"
				case "DELETE /api/v1/hosts/{host}/instances/{name}/snapshots/{snapshot}":
					rec.Action, rec.Risk = "snapshot.delete", "critical"
				case "POST /api/v1/hosts/{host}/instances/{name}/snapshots/{snapshot}/restore":
					rec.Action, rec.Risk = "snapshot.restore", "high"
				}
			}
			if pattern == "DELETE /api/v1/hosts/{host}/instances/{name}" && !s.CanDeleteInstance(u) {
				reject(w, r, 403, "role_denied")
				return
			}
			if u.Role != Admin && u.Role != minRole && minRole != Viewer {
				reject(w, r, 403, "role_denied")
				return
			}
			host := r.PathValue("host")
			if pattern == "GET /ws/events" {
				ids := r.URL.Query()["host_id"]
				if len(ids) != 1 || ids[0] == "" {
					reject(w, r, 400, "host_required")
					return
				}
				host = ids[0]
			}
			if host != "" && !u.AllowsHost(host) {
				reject(w, r, 403, "host_denied")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	grant("GET /{$}", Viewer)
	grant("GET /hosts/{host}/instances", Viewer)
	grant("GET /hosts/{host}/instances/{name}", Viewer)
	grant("GET /hosts/{host}/instances/{name}/detail", Viewer)
	grant("GET /hosts/{host}/instances/new", Operator)
	grant("GET /hosts/{host}/instances/{name}/terminal", Operator)
	grant("GET /api/v1/hosts/{host}/operations/{id}", Viewer)
	grant("GET /hosts/{host}/operations", Viewer)
	grant("GET /api/v1/hosts", Viewer)
	for _, kind := range []string{"images", "profiles", "networks", "storage-pools", "projects"} {
		grant("GET /hosts/{host}/resources/"+kind, Viewer)
	}
	for _, resource := range []string{"instances", "images", "profiles", "networks", "storage-pools", "projects", "operations"} {
		grant("GET /api/v1/hosts/{host}/"+resource, Viewer)
	}
	grant("GET /api/v1/hosts/{host}/instances/{name}", Viewer)
	grant("GET /api/v1/hosts/{host}/instances/{name}/snapshots", Viewer)
	grant("GET /audit", Admin)
	grant("GET /api/v1/audit", Admin)
	grant("GET /ws/events", Viewer)
	grant("GET /ws/sessions/{id}", Operator)
	for _, pattern := range []string{
		"POST /api/v1/hosts/{host}/instances",
		"PUT /api/v1/hosts/{host}/instances/{name}",
		"PATCH /api/v1/hosts/{host}/instances/{name}",
		"POST /api/v1/hosts/{host}/instances/{name}/state",
		"POST /api/v1/hosts/{host}/confirm-tokens",
		"POST /api/v1/hosts/{host}/instances/{name}/snapshots",
		"DELETE /api/v1/hosts/{host}/instances/{name}/snapshots/{snapshot}",
		"POST /api/v1/hosts/{host}/instances/{name}/snapshots/{snapshot}/restore",
		"POST /api/v1/hosts/{host}/operations/{id}/cancel",
		"POST /api/v1/hosts/{host}/instances/{name}/exec-session",
	} {
		grant(pattern, Operator)
	}
	grant("DELETE /api/v1/hosts/{host}/instances/{name}", Operator)
	return mux
}

// CanDeleteInstance is shared by confirmation issuance and deletion.
func (s *Service) CanDeleteInstance(u User) bool {
	return u.Role == Admin || (u.Role == Operator && s.opts.OperatorCanDelete)
}
