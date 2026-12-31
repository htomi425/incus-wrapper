package guard

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

const (
	createInstance = "instance.create"
	createSnapshot = "snapshot.create"
)

// Only accept wizard inputs. In particular, user-supplied device paths,
// raw configuration, source credentials and migration modes are not allowed.
type imageSource struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Alias       string `json:"alias"`
	Server      string `json:"server"`
	Protocol    string `json:"protocol"`
	Mode        string `json:"mode"`
}
type createRequest struct {
	Name     string           `json:"name"`
	Type     api.InstanceType `json:"type"`
	Source   imageSource      `json:"source"`
	Profiles []string         `json:"profiles"`
	CPU      int              `json:"cpu"`
	Memory   int              `json:"memory_mib"`
	Disk     int              `json:"disk_gib"`
	Pool     string           `json:"pool"`
	Network  string           `json:"network"`
}

var fingerprint = regexp.MustCompile("^[a-fA-F0-9]{64}$")
var instanceName = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")

func (s imageSource) valid() bool {
	if s.Type != "image" {
		return false
	}
	if s.Fingerprint != "" {
		return fingerprint.MatchString(s.Fingerprint) && s.Alias == "" && s.Server == "" && s.Mode == "" && s.Protocol == ""
	}
	u, err := url.Parse(s.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(s.Server, "#\\") {
		return false
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return false
		}
	}
	return s.Mode == "pull" && (s.Protocol == "incus" || s.Protocol == "simplestreams") && strings.TrimSpace(s.Alias) != "" && !strings.ContainsAny(s.Alias, "\r\n\x00")
}

func (in createRequest) build() (api.InstancesPost, bool) {
	var req api.InstancesPost
	if !instanceName.MatchString(in.Name) || (in.Type != api.InstanceTypeContainer && in.Type != api.InstanceTypeVM) || !in.Source.valid() || in.CPU < 0 || in.Memory < 0 || in.Disk < 0 {
		return req, false
	}
	for _, name := range in.Profiles {
		if !segment(name) {
			return req, false
		}
	}
	req.Name, req.Type, req.Profiles = in.Name, in.Type, in.Profiles
	s := in.Source
	req.Source = api.InstanceSource{Type: s.Type, Fingerprint: s.Fingerprint, Alias: s.Alias, Server: s.Server, Protocol: s.Protocol, Mode: s.Mode}
	req.Config = api.ConfigMap{}
	if in.CPU > 0 {
		req.Config["limits.cpu"] = strconv.Itoa(in.CPU)
	}
	if in.Memory > 0 {
		req.Config["limits.memory"] = strconv.Itoa(in.Memory) + "MiB"
	}
	req.Devices = api.DevicesMap{}
	if in.Disk > 0 || in.Pool != "" {
		if !segment(in.Pool) {
			return req, false
		}
		root := map[string]string{"type": "disk", "path": "/", "pool": in.Pool}
		if in.Disk > 0 {
			root["size"] = strconv.Itoa(in.Disk) + "GiB"
		}
		req.Devices["root"] = root
	}
	if in.Network != "" {
		if !segment(in.Network) {
			return req, false
		}
		req.Devices["eth0"] = map[string]string{"type": "nic", "name": "eth0", "network": in.Network}
	}
	return req, true
}

func (g *Guard) create(snapshot bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := audit.From(r)
		var b binding
		var action func(incus.InstanceServer) (incus.Operation, error)
		if snapshot {
			var input struct {
				Name string `json:"name"`
			}
			if !decode(w, r, &input) {
				deny(w, rec, 400, "invalid_snapshot")
				return
			}
			name := r.PathValue("name")
			b = binding{action: createSnapshot, target: r.PathValue("host") + "/" + name, snapshot: input.Name}
			action = func(s incus.InstanceServer) (incus.Operation, error) {
				return s.CreateInstanceSnapshot(name, api.InstanceSnapshotsPost{Name: input.Name})
			}
		} else {
			var input createRequest
			if !decode(w, r, &input) {
				deny(w, rec, 400, "invalid_instance")
				return
			}
			post, ok := input.build()
			if !ok {
				deny(w, rec, 400, "invalid_instance")
				return
			}
			b = binding{action: createInstance, target: r.PathValue("host") + "/" + post.Name}
			action = func(s incus.InstanceServer) (incus.Operation, error) { return s.CreateInstance(post) }
		}
		if !g.authorize(w, r, &b, false) {
			return
		}
		g.submit(w, r, b, func(ctx context.Context, b binding) (incuspool.Operation, error) { return g.mutate(ctx, b, action) })
	}
}
