package main

import (
	"crypto/rand"
	"net/http"
	"strings"

	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
)

func (d *dashboard) registerWorkflows(mux *http.ServeMux) {
	for _, file := range []string{"workflows.js", "terminal.js", "vendor/xterm.js", "vendor/addon-fit.js", "vendor/xterm.css", "vendor/xterm.txt", "vendor/addon-fit.txt"} {
		mux.HandleFunc("GET /assets/"+file, func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, assets, file) })
	}
	mux.HandleFunc("GET /hosts/{host}/instances/{name}/detail", d.resource("instances/{name}"))
	mux.HandleFunc("GET /hosts/{host}/instances/new", d.workflow("wizard"))
	mux.HandleFunc("GET /hosts/{host}/instances/{name}/terminal", d.workflow("terminal"))
	mux.HandleFunc("GET /api/v1/hosts/{host}/instances/{name}/snapshots", d.snapshots)
	mux.HandleFunc("GET /api/v1/hosts/{host}/operations/{id}", d.track)
}

func (d *dashboard) workflow(screen string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := view{Screen: screen, User: auth.Current(r), Host: r.PathValue("host")}
		client, err := d.scope(r, &v)
		if err != nil {
			httpapi.WriteError(w, problem(err))
			return
		}
		if !v.Writable {
			httpapi.Reject(w, 403, "host_read_only")
			return
		}
		switch screen {
		case "wizard":
			for _, h := range d.pool.Hosts() {
				if !h.ReadOnly && v.User.AllowsHost(h.ID) {
					v.Hosts = append(v.Hosts, hostRow{ID: h.ID})
				}
			}
		case "terminal":
			name := r.PathValue("name")
			if !validName(name) {
				httpapi.Reject(w, 400, "invalid_name")
				return
			}
			i, _, err := client.GetInstance(name)
			if err != nil {
				httpapi.WriteError(w, problem(err))
				return
			}
			if i.Name != name || i.Project != "" && i.Project != v.Project {
				httpapi.WriteError(w, problem(denied()))
				return
			}
			v.Instance = summary(*i)
			v.Nonce = rand.Text()
			const policy = "Content-Security-Policy"
			w.Header().Set(policy, strings.Replace(w.Header().Get(policy), "style-src 'self'", "style-src 'self' 'nonce-"+v.Nonce+"'", 1))
		}
		d.render(w, "dashboard.html", v)
	}
}

func (d *dashboard) snapshots(w http.ResponseWriter, r *http.Request) {
	v := view{User: auth.Current(r), Host: r.PathValue("host")}
	client, err := d.scope(r, &v)
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	name := r.PathValue("name")
	if !validName(name) {
		httpapi.Reject(w, 400, "invalid_name")
		return
	}
	list, err := client.GetInstanceSnapshotNames(name)
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	writeData(w, list)
}

// Avoid an unscoped lookup by UUID. Only consult the authorized project's
// current list or its bounded history of completed operations.
func (d *dashboard) track(w http.ResponseWriter, r *http.Request) {
	v := view{User: auth.Current(r), Host: r.PathValue("host"), Screen: "operations"}
	client, err := d.scope(r, &v)
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	id := r.PathValue("id")
	if !validName(id) {
		httpapi.Reject(w, 400, "invalid_id")
		return
	}
	if _, err = v.load(client, ""); err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	for _, op := range v.Operations {
		if op.ID == id {
			writeData(w, op)
			return
		}
	}
	if op, ok := d.pool.Completed(v.Host, v.Project, id); ok {
		writeData(w, op)
		return
	}
	httpapi.Reject(w, 404, "operation_not_found")
}
