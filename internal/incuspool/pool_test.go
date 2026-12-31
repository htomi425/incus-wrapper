package incuspool

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/htomi425/incus-wrapper/internal/config"
	"github.com/lxc/incus/v7/shared/api"
)

func fixture(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		_, _ = fmt.Fprint(w, `{"type":"sync","metadata":["/1.0"]}`)
	case "/1.0":
		_, _ = fmt.Fprint(w, `{"type":"sync","metadata":{"api_extensions":["projects"],"auth":"trusted"}}`)
	default:
		http.NotFound(w, r)
	}
}

func TestUnixPool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "socket")
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected method")
		}
		fixture(w, r)
	}))
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	p := New([]config.Host{{ID: "local", Transport: "unix", UnixSocket: path, DefaultProject: "lab"}}, config.Options{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			c, ext, err := p.Get("local")
			if err != nil {
				t.Error(err)
				return
			}
			info, err := c.GetConnectionInfo()
			if err != nil || info.Project != "lab" || len(ext) != 1 || ext[0] != "projects" || !c.HasExtension("projects") {
				t.Error("missing metadata")
				return
			}
			ext[0] = "changed"
		})
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Errorf("got %d requests", calls.Load())
	}
	p.Close()
	if _, _, err := p.Get("local"); err == nil {
		t.Error("closed pool accepted request")
	}
}

func TestErrorsAndRetry(t *testing.T) {
	for _, status := range []int{403, 412, 502} {
		err := Normalize(fmt.Errorf("wrapped: %w", api.StatusErrorf(status, "sentinel")))
		var e *Error
		if !errors.As(err, &e) || e.Status != status || e.UpstreamStatus != status || strings.Contains(err.Error(), "sentinel") {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "missing")
	p := New([]config.Host{{ID: "offline", Transport: "unix", UnixSocket: path}}, config.Options{})
	defer p.Close()
	_, _, err := p.Get("offline")
	var e *Error
	if !errors.As(err, &e) || e.Status != 502 || e.UpstreamStatus != 0 {
		t.Fatal(err)
	}
}

func TestMutualTLS(t *testing.T) {
	var denied atomic.Bool
	denied.Store(true)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.Version != tls.VersionTLS13 || len(r.TLS.PeerCertificates) == 0 {
			t.Error("missing mTLS")
		}
		if denied.Swap(false) {
			w.WriteHeader(403)
			_, _ = fmt.Fprint(w, `{"type":"error","error":"sentinel","error_code":403}`)
			return
		}
		fixture(w, r)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()
	dir := t.TempDir()
	cert := srv.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	crt := write("client.crt", "CERTIFICATE", cert.Certificate[0])
	cfg := config.TLS{CAFile: crt, ClientCertFile: crt, ClientKeyFile: write("client.key", "PRIVATE KEY", key)}
	host := config.Host{ID: "remote", Transport: "tls", Endpoint: srv.URL, TLS: &cfg}
	p := New([]config.Host{host}, config.Options{})
	defer p.Close()
	_, _, err = p.Get(host.ID)
	var e *Error
	if !errors.As(err, &e) || e.Status != 403 || strings.Contains(err.Error(), "sentinel") {
		t.Fatal(err)
	}
	if _, _, err := p.Get(host.ID); err != nil {
		t.Fatal(err)
	}
	cfg.CAFile = ""
	for _, ok := range []bool{true, false} {
		cfg.ServerFingerprint = fmt.Sprintf("%x", sha256.Sum256(cert.Certificate[0]))
		if !ok {
			cfg.ServerFingerprint = strings.Repeat("0", 64)
		}
		pinned := New([]config.Host{host}, config.Options{})
		_, _, err := pinned.Get(host.ID)
		pinned.Close()
		if (err == nil) != ok {
			t.Errorf("pin match=%v, err=%v", ok, err)
		}
	}
	cfg.CAFile = crt
	cfg.ServerFingerprint = ""
	if err := os.Chmod(cfg.ClientKeyFile, 0644); err != nil {
		t.Fatal(err)
	}
	next := New([]config.Host{host}, config.Options{})
	defer next.Close()
	_, _, err = next.Get(host.ID)
	if !errors.As(err, &e) || e.Code != "incus_credentials" || e.UpstreamStatus != 0 || !strings.Contains(e.Message, "client_key_file") || strings.Contains(e.Message, dir) {
		t.Fatal("expected a field-specific credential error without a file path")
	}
}

func TestOfflineMetadata(t *testing.T) {
	tags := []string{"first"}
	p := New([]config.Host{{ID: "b", Mode: "cluster", ReadOnly: true, Tags: tags, DefaultProject: "lab"}, {ID: "a"}}, config.Options{})
	defer p.Close()
	tags[0] = "changed"
	list := p.Hosts()
	if len(list) != 2 || list[0].ID != "a" || list[0].DefaultProject != "default" {
		t.Fatal("unexpected host list")
	}
	list[1].Tags[0] = "changed"
	h, ok := p.Host("b")
	if !ok || !h.ReadOnly || h.Mode != "cluster" || h.DefaultProject != "lab" || h.Tags[0] != "first" {
		t.Fatal("invalid host snapshot")
	}
	if _, ok := p.Host("missing"); ok {
		t.Fatal("unknown host accepted")
	}
}
