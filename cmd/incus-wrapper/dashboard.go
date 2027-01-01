package main

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type dashboard struct {
	access *auth.Service
	pool   *incuspool.Pool
	logger *audit.Logger
	page   *template.Template
}
type hostRow struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	Mode       string `json:"mode"`
	ReadOnly   bool   `json:"read_only"`
	Version    string `json:"version,omitempty"`
	Health     string `json:"health"`
	Active     int    `json:"active_operations"`
	Extensions int    `json:"extension_count"`
}
type instanceRow struct {
	Active       bool           `json:"-"`
	Name         string         `json:"name"`
	Kind         string         `json:"type"`
	Member       string         `json:"location"`
	Status       string         `json:"status"`
	Code         api.StatusCode `json:"status_code"`
	Architecture string         `json:"architecture"`
	CPU          string         `json:"cpu"`
	Memory       string         `json:"memory"`
	Devices      int            `json:"devices"`
	Profiles     []string       `json:"profiles,omitempty"`
	ETag         string         `json:"-"`
}
type operationRow struct {
	ID          string         `json:"id"`
	Description string         `json:"description"`
	Status      string         `json:"status"`
	Code        api.StatusCode `json:"status_code"`
	MayCancel   bool           `json:"may_cancel"`
	Progress    *int           `json:"progress,omitempty"`
	Updated     time.Time      `json:"updated_at"`
}
type view struct {
	Audit                          auditView
	Inventory                      inventory
	User                           auth.User
	Screen, Project, Host, Problem string
	Projects                       []string
	Hosts                          []hostRow
	Online, Active                 int
	Instances                      []instanceRow
	Instance                       instanceRow
	Operations                     []operationRow
	Writable, Cluster              bool
	CanDelete, CanOperate          bool
	Snapshots                      []string
	SnapshotError                  bool
	Nonce                          string
}

func registerDashboard(mux *http.ServeMux, a *auth.Service, p *incuspool.Pool, l *audit.Logger) {
	page := template.Must(template.New("pages").Funcs(template.FuncMap{"segment": url.PathEscape, "sub": func(a, b int) int { return a - b }}).ParseFS(assets, "index.html", "dashboard.html", "workflows.html", "resources.html", "audit.html"))
	d := &dashboard{a, p, l, page}
	mux.HandleFunc("GET /assets/dashboard.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, assets, "dashboard.js") })
	d.registerWorkflows(mux)
	mux.HandleFunc("GET /audit", d.auditLog)
	mux.HandleFunc("GET /api/v1/audit", d.auditLog)
	mux.HandleFunc("GET /{$}", d.home)
	mux.HandleFunc("GET /api/v1/hosts", d.home)
	for _, route := range []string{"instances", "instances/{name}", "operations"} {
		for _, prefix := range []string{"GET /hosts/{host}/", "GET /api/v1/hosts/{host}/"} {
			mux.HandleFunc(prefix+route, d.resource(route))
		}
	}
	for _, tab := range resourceTabs {
		mux.HandleFunc("GET /hosts/{host}/resources/"+tab.Kind, d.resource(tab.Kind))
		mux.HandleFunc("GET /api/v1/hosts/{host}/"+tab.Kind, d.resource(tab.Kind))
	}
	mux.HandleFunc("POST /api/v1/hosts/{host}/operations/{id}/cancel", d.cancel)
	mux.HandleFunc("GET /ws/events", d.events)
}

func writeData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	body := map[string]any{"data": data}
	if i, ok := data.(instanceRow); ok && i.ETag != "" {
		body["etag"] = i.ETag
	}
	if json.NewEncoder(w).Encode(body) != nil {
		log.Print("dashboard response failed")
	}
}
func problem(err error) *incuspool.Error {
	var e *incuspool.Error
	if errors.As(incuspool.Normalize(err), &e) {
		return e
	}
	return &incuspool.Error{Status: 502, Code: "incus_error", Message: "Incus request failed"}
}
func (d *dashboard) render(w http.ResponseWriter, name string, v any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if d.page.ExecuteTemplate(w, name, v) != nil {
		log.Print("dashboard rendering failed")
	}
}

func (d *dashboard) home(w http.ResponseWriter, r *http.Request) {
	if !d.access.Configured() {
		d.render(w, "index.html", false)
		return
	}
	v := view{User: auth.Current(r), Screen: "Hosts"}
	var allowed []incuspool.HostInfo
	for _, h := range d.pool.Hosts() {
		if v.User.AllowsHost(h.ID) {
			allowed = append(allowed, h)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v.Hosts = make([]hostRow, len(allowed))
	var wg sync.WaitGroup
	for i, h := range allowed {
		wg.Go(func() {
			row := hostRow{ID: h.ID, Name: h.DisplayName, Mode: h.Mode, ReadOnly: h.ReadOnly, Health: "Online"}
			if row.Name == "" {
				row.Name = h.ID
			}
			if err := d.inspect(ctx, h, &row); err != nil {
				row.Health = "Offline"
				if problem(err).Status == 403 {
					row.Health = "Access denied (403)"
				}
			}
			v.Hosts[i] = row
		})
	}
	wg.Wait()
	for _, row := range v.Hosts {
		if row.Health == "Online" {
			v.Online++
			v.Active += row.Active
		}
	}
	if r.URL.Path != "/" {
		writeData(w, v.Hosts)
		return
	}
	d.render(w, "dashboard.html", v)
}

func (d *dashboard) inspect(ctx context.Context, h incuspool.HostInfo, row *hostRow) error {
	client, err := d.pool.Client(ctx, h.ID)
	if err != nil {
		return err
	}
	info, _, err := client.GetServer()
	if err != nil {
		return err
	}
	if info.Auth == "untrusted" {
		return denied()
	}
	_, err = projects(client, h.DefaultProject)
	if err != nil {
		return err
	}
	ops, err := client.UseProject(h.DefaultProject).GetOperations()
	if err != nil {
		return err
	}
	row.Version = info.Environment.ServerVersion
	row.Extensions = len(info.APIExtensions)
	for _, op := range ops {
		if !op.StatusCode.IsFinal() {
			row.Active++
		}
	}
	return nil
}

func denied() error {
	return &incuspool.Error{Status: 403, Code: "access_denied", Message: "Access denied"}
}
func validName(s string) bool {
	return s != "" && s != "." && s != ".." && utf8.ValidString(s) && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Use the current credential's visible projects, even when a hub is cached.
func projects(client incus.InstanceServer, selected string) ([]string, error) {
	names := []string{api.ProjectDefaultName}
	if client.HasExtension("projects") {
		var err error
		names, err = client.UseProject("").GetProjectNames()
		if err != nil {
			return nil, err
		}
	}
	if selected != "" && !slices.Contains(names, selected) {
		return nil, denied()
	}
	slices.Sort(names)
	return names, nil
}

func (d *dashboard) scope(r *http.Request, v *view) (incus.InstanceServer, error) {
	h, ok := d.pool.Host(v.Host)
	if !ok || !v.User.AllowsHost(v.Host) {
		return nil, denied()
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	v.Project = h.DefaultProject
	if q.Has("project") {
		v.Project = q.Get("project")
	}
	if err != nil || len(q["project"]) > 1 || !validName(v.Project) || q.Has("all-projects") {
		return nil, &incuspool.Error{Status: 400, Code: "invalid_project", Message: "Invalid project"}
	}
	v.Cluster = h.Mode == "cluster"
	v.CanOperate = v.User.Role == auth.Admin || v.User.Role == auth.Operator
	v.Writable = !h.ReadOnly && v.CanOperate
	v.CanDelete = v.Writable && d.access.CanDeleteInstance(v.User)
	client, err := d.pool.Client(r.Context(), v.Host)
	if err != nil {
		return nil, err
	}
	if v.Screen == "projects" && !q.Has("project") && strings.HasPrefix(r.URL.Path, "/api/") {
		v.Project = ""
	}
	v.Projects, err = projects(client, v.Project)
	if err != nil {
		return nil, err
	}
	return client.UseProject(v.Project), nil
}

func (d *dashboard) resource(route string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := view{User: auth.Current(r), Host: r.PathValue("host"), Screen: route}
		client, err := d.scope(r, &v)
		var data any
		if err == nil {
			data, err = v.load(client, r)
			if err == nil && route == "instances/{name}" && !strings.HasPrefix(r.URL.Path, "/api/") {
				v.Snapshots, err = client.GetInstanceSnapshotNames(v.Instance.Name)
				if err != nil {
					v.SnapshotError = true
					v.Snapshots = nil
					err = nil
				}
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if err != nil {
				httpapi.WriteError(w, problem(err))
				return
			}
			writeData(w, data)
			return
		}
		if err != nil {
			e := problem(err)
			v.Problem = e.Message
			v.Project = ""
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(e.Status)
		}
		d.render(w, "dashboard.html", v)
	}
}

func (v *view) load(client incus.InstanceServer, r *http.Request) (any, error) {
	name := r.PathValue("name")
	switch v.Screen {
	case "images", "profiles", "networks", "storage-pools", "projects":
		return v.listResources(client, r.URL.Query())
	case "instances":
		instances, err := client.GetInstances(api.InstanceTypeAny)
		if err != nil {
			return nil, err
		}
		v.Instances = []instanceRow{}
		for _, i := range instances {
			if (i.Project == "" || i.Project == v.Project) && validName(i.Name) {
				v.Instances = append(v.Instances, summary(i))
			}
		}
		sort.Slice(v.Instances, func(i, j int) bool { return v.Instances[i].Name < v.Instances[j].Name })
		return v.Instances, nil
	case "instances/{name}":
		if !validName(name) {
			return nil, denied()
		}
		i, etag, err := client.GetInstance(name)
		if err != nil {
			return nil, err
		}
		if i.Name != name || (i.Project != "" && i.Project != v.Project) {
			return nil, denied()
		}
		v.Instance = summary(*i)
		v.Instance.ETag = etag
		return v.Instance, nil
	default:
		ops, err := client.GetOperations()
		if err != nil {
			return nil, err
		}
		v.Operations = []operationRow{}
		for _, op := range ops {
			if !validName(op.ID) {
				continue
			}
			v.Operations = append(v.Operations, operationRow{ID: op.ID, Description: op.Description, Code: op.StatusCode, Status: op.StatusCode.String(), MayCancel: op.MayCancel && !op.StatusCode.IsFinal(), Updated: op.UpdatedAt, Progress: progress(op)})
		}
		sort.Slice(v.Operations, func(i, j int) bool { return v.Operations[i].Updated.After(v.Operations[j].Updated) })
		return v.Operations, nil
	}
}

func summary(i api.Instance) instanceRow {
	return instanceRow{Active: i.IsActive(), Name: i.Name, Kind: string(i.Type), Member: i.Location, Status: i.StatusCode.String(), Code: i.StatusCode, Architecture: i.Architecture, CPU: i.ExpandedConfig["limits.cpu"], Memory: i.ExpandedConfig["limits.memory"], Devices: len(i.ExpandedDevices), Profiles: i.Profiles}
}

var percent = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,3})%`)

func progress(op api.Operation) *int {
	if op.StatusCode == api.Success {
		return new(100)
	}
	for k, value := range op.Metadata {
		if k != "progress" && !strings.HasSuffix(k, "_progress") {
			continue
		}
		if fields, ok := value.(map[string]any); ok {
			value = fields["percent"]
		}
		switch val := value.(type) {
		case float64:
			if val >= 0 && val <= 100 {
				return new(int(val))
			}
		case string:
			if n, err := strconv.Atoi(val); err == nil && n >= 0 && n <= 100 {
				return &n
			}
			if m := percent.FindStringSubmatch(val); m != nil {
				n, _ := strconv.Atoi(m[1])
				if n <= 100 {
					return &n
				}
			}
		}
	}
	return nil
}
