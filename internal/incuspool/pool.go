// Package incuspool owns one official Incus client per validated host.
package incuspool

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/htomi425/incus-wrapper/internal/config"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// Error is safe to expose without the upstream message or transport details.
type Error struct {
	Status         int    `json:"-"`
	Code           string `json:"code"`
	Message        string `json:"message"`
	UpstreamStatus int    `json:"upstream_status"`
}

func (e *Error) Error() string { return e.Message }

func Normalize(err error) error {
	if err == nil {
		return nil
	}
	var known *Error
	if errors.As(err, &known) {
		return known
	}
	status, ok := api.StatusErrorMatch(err)
	if !ok {
		return &Error{502, "incus_unreachable", "Incus request failed", 0}
	}
	switch status {
	case 403:
		return &Error{403, "incus_forbidden", "Incus denied access", status}
	case 412:
		return &Error{412, "etag_mismatch", "Resource has changed", status}
	case 400, 401, 404, 409, 429:
		return &Error{status, "incus_error", http.StatusText(status), status}
	default:
		return &Error{502, "incus_error", "Incus request failed", status}
	}
}

type Pool struct {
	ctx    context.Context
	cancel context.CancelFunc
	hosts  map[string]*entry
	opts   config.Options
}

type entry struct {
	gate       chan struct{}
	host       config.Host
	hubs       map[string]*Hub
	server     incus.InstanceServer
	extensions []string
}

func New(hosts []config.Host, opts config.Options) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{ctx: ctx, cancel: cancel, hosts: make(map[string]*entry), opts: opts}
	for _, h := range hosts {
		h.Tags = slices.Clone(h.Tags)
		p.hosts[h.ID] = &entry{host: h, gate: make(chan struct{}, 1)}
	}
	return p
}

// Initialization includes network I/O. A queued caller must be able to
// leave without waiting for the preceding attempt or starting another one.
func (e *entry) lock(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case e.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			e.unlock()
			return err
		}
		return nil
	}
}

func (e *entry) unlock() { <-e.gate }

func (p *Pool) Close() {
	p.cancel()
	for _, e := range p.hosts {
		e.gate <- struct{}{}
		for _, hub := range e.hubs {
			hub.Close()
		}
		if e.server != nil {
			e.server.Disconnect()
			e.server = nil
		}
		e.unlock()
	}
}

// Get retries failed initialization and isolates project selection per caller.
// The pool owns Disconnect. Callers must not disconnect the returned view.
func (p *Pool) Get(id string) (incus.InstanceServer, []string, error) {
	return p.get(p.ctx, id)
}

func (p *Pool) get(ctx context.Context, id string) (incus.InstanceServer, []string, error) {
	e := p.hosts[id]
	if e == nil {
		return nil, nil, &Error{404, "unknown_host", "Unknown host", 0}
	}
	if err := e.lock(ctx); err != nil {
		return nil, nil, err
	}
	defer e.unlock()
	if err := p.ctx.Err(); err != nil {
		return nil, nil, err
	}
	if e.server == nil {
		server, extensions, err := p.connect(ctx, e.host)
		if err != nil {
			return nil, nil, Normalize(err)
		}
		e.server, e.extensions = server, extensions
	}
	return e.server.UseProject(e.host.DefaultProject), slices.Clone(e.extensions), nil
}

func (p *Pool) connect(ctx context.Context, h config.Host) (incus.InstanceServer, []string, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	args := &incus.ConnectionArgs{HTTPClient: client, SkipGetServer: true, SkipGetEvents: true, MaxResponseSize: 16 << 20}
	var server incus.InstanceServer
	var err error
	switch h.Transport {
	case "unix":
		server, err = incus.ConnectIncusUnixWithContext(ctx, h.UnixSocket, args)
	case "tls":
		if h.TLS == nil || (h.TLS.CAFile == "") == (h.TLS.ServerFingerprint == "") {
			return nil, nil, errors.New("invalid TLS trust settings")
		}
		args.TLSClientCert, args.TLSClientKey, args.TLSCA, err = h.TLS.ReadCredentials(p.opts)
		if err != nil {
			return nil, nil, &Error{502, "incus_credentials", err.Error(), 0}
		}
		if h.TLS.ServerFingerprint != "" {
			// Replace CA verification with an exact leaf pin during the handshake.
			args.InsecureSkipVerify = true
		}
		server, err = incus.ConnectIncusWithContext(ctx, strings.TrimSuffix(h.Endpoint, "/"), args)
	default:
		return nil, nil, errors.New("invalid transport")
	}
	if err != nil {
		return nil, nil, err
	}
	// Keep credentials scoped to this registry entry.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	transport, ok := client.Transport.(*http.Transport)
	if !ok || (h.Transport == "tls" && transport.TLSClientConfig == nil) {
		server.Disconnect()
		return nil, nil, errors.New("invalid Incus transport")
	}
	transport.Proxy = nil
	if transport.TLSClientConfig != nil {
		transport.TLSClientConfig.MinVersion = tls.VersionTLS13
		if args.InsecureSkipVerify {
			transport.TLSClientConfig.VerifyConnection = verifyPin(h.TLS.ServerFingerprint)
		}
	}

	// GET / advertises API versions. Extensions are on GET /1.0.
	root, _, err := server.RawQuery(http.MethodGet, "/", nil, "")
	if err == nil {
		var versions []string
		versions, err = root.MetadataAsStringSlice()
		if err == nil && !slices.Contains(versions, "/1.0") {
			err = errors.New("missing Incus API v1")
		}
	}
	if err != nil {
		server.Disconnect()
		return nil, nil, err
	}
	info, _, err := server.GetServer()
	if err != nil {
		server.Disconnect()
		return nil, nil, err
	}
	if info.Auth == "untrusted" {
		server.Disconnect()
		return nil, nil, api.StatusErrorf(http.StatusForbidden, "untrusted client")
	}
	// Retain the discovery cache, but never cache the initiating session's context.
	shared, err := clientContext(server, p.ctx)
	if err != nil {
		server.Disconnect()
		return nil, nil, err
	}
	return shared, info.APIExtensions, nil
}

func clientContext(server incus.InstanceServer, ctx context.Context) (incus.InstanceServer, error) {
	client, ok := server.(*incus.ProtocolIncus)
	if !ok {
		return nil, errors.New("unsupported Incus client")
	}
	return client.WithContext(ctx), nil
}

func verifyPin(pin string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) > 0 {
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if strings.EqualFold(hex.EncodeToString(sum[:]), pin) {
				return nil
			}
		}
		return errors.New("server certificate fingerprint mismatch")
	}
}

// Hub starts a single shared subscription on demand. The pool owns shutdown.
func (p *Pool) Hub(id string) (*Hub, error) {
	return p.ProjectHub(id, "")
}

// ProjectHub keeps event delivery and /wait scoped to the same project as
// the mutation. Only allocate additional streams for existing projects.
func (p *Pool) ProjectHub(id, project string) (*Hub, error) {
	return p.projectHub(p.ctx, id, project)
}

// ProjectHubContext limits discovery and project validation to the caller's
// lifetime. The pool still owns the cached client and subscription.
func (p *Pool) ProjectHubContext(ctx context.Context, id, project string) (*Hub, error) {
	lookup, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	return p.projectHub(lookup, id, project)
}

func (p *Pool) projectHub(ctx context.Context, id, project string) (*Hub, error) {
	server, _, err := p.get(ctx, id)
	if err != nil {
		return nil, err
	}
	info, _ := p.Host(id)
	if project == "" {
		project = info.DefaultProject
	}
	e := p.hosts[id]
	if err := e.lock(ctx); err != nil {
		return nil, err
	}
	cached := e.hubs[project]
	e.unlock()
	if cached != nil {
		return cached, nil
	}
	if project != info.DefaultProject {
		probe, err := clientContext(server, ctx)
		if err != nil {
			return nil, err
		}
		if _, _, err := probe.GetProject(project); err != nil {
			return nil, Normalize(err)
		}
		server = server.UseProject(project)
	}
	if err := e.lock(ctx); err != nil {
		return nil, err
	}
	defer e.unlock()
	if err := p.ctx.Err(); err != nil {
		return nil, err
	}
	if e.hubs == nil {
		e.hubs = make(map[string]*Hub)
	}
	if e.hubs[project] == nil {
		e.hubs[project] = newHub(id, server)
	}
	return e.hubs[project], nil
}

// HostInfo is the public subset of registry configuration. Reading it never
// dials a host or exposes endpoints, sockets or credential paths.
type HostInfo struct {
	ID             string   `json:"id"`
	DisplayName    string   `json:"display_name"`
	Mode           string   `json:"mode"`
	DefaultProject string   `json:"default_project"`
	ReadOnly       bool     `json:"read_only"`
	Tags           []string `json:"tags"`
}

func (p *Pool) Host(id string) (HostInfo, bool) {
	e, ok := p.hosts[id]
	if !ok {
		return HostInfo{}, false
	}
	h := e.host
	project := h.DefaultProject
	if project == "" {
		project = api.ProjectDefaultName
	}
	return HostInfo{ID: id, DisplayName: h.DisplayName, Mode: h.Mode, DefaultProject: project, ReadOnly: h.ReadOnly, Tags: slices.Clone(h.Tags)}, true
}

// Hosts returns snapshots in ID order. HTTP callers must filter by user.
func (p *Pool) Hosts() []HostInfo {
	out := make([]HostInfo, 0, len(p.hosts))
	for _, id := range slices.Sorted(maps.Keys(p.hosts)) {
		h, _ := p.Host(id)
		out = append(out, h)
	}
	return out
}

// Client returns a request-scoped view. The pool retains the connection.
func (p *Pool) Client(ctx context.Context, id string) (incus.InstanceServer, error) {
	server, _, err := p.get(ctx, id)
	if err != nil {
		return nil, err
	}
	return clientContext(server, ctx)
}

// Completed reads an existing project's final outcome without creating a hub.
func (p *Pool) Completed(host, project, id string) (Operation, bool) {
	e := p.hosts[host]
	if e == nil || e.lock(p.ctx) != nil {
		return Operation{}, false
	}
	hub := e.hubs[project]
	e.unlock()
	if hub == nil {
		return Operation{}, false
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	op, ok := hub.ops[id]
	return op, ok && op.StatusCode.IsFinal()
}
