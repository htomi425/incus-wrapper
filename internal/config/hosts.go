// Package config loads the operator's external host registry.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v4"
)

type Host struct {
	ID             string   `yaml:"id"`
	DisplayName    string   `yaml:"display_name"`
	Mode           string   `yaml:"mode"`
	Transport      string   `yaml:"transport"`
	UnixSocket     string   `yaml:"unix_socket"`
	Endpoint       string   `yaml:"endpoint"`
	DefaultProject string   `yaml:"default_project"`
	ReadOnly       bool     `yaml:"-"`
	Tags           []string `yaml:"tags"`
	TLS            *TLS     `yaml:"tls"`
}

type TLS struct {
	CAFile            string `yaml:"ca_file"`
	ServerFingerprint string `yaml:"server_fingerprint"`
	ClientCertFile    string `yaml:"client_cert_file"`
	ClientKeyFile     string `yaml:"client_key_file"`
}

type Options struct {
	DevAllowInsecureKeyPermissions bool
}

// LoadHosts returns no partial registry on error. Decoder errors can contain
// arbitrary input, including credentials, so never propagate their text.
func LoadHosts(path string, opts Options) ([]Host, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read host configuration")
	}
	type hostEntry struct {
		Host          `yaml:",inline"`
		ReadOnlyValue yaml.Node `yaml:"read_only"`
	}
	var docs []struct {
		Hosts []*hostEntry `yaml:"hosts"`
	}
	if err := yaml.Load(data, &docs, yaml.WithKnownFields(), yaml.WithAllDocuments()); err != nil || len(docs) != 1 || docs[0].Hosts == nil {
		return nil, errors.New("expected one YAML document with a hosts list and known fields")
	}
	hosts := make([]Host, len(docs[0].Hosts))
	seen := make(map[string]bool)
	for i, h := range docs[0].Hosts {
		if h == nil {
			return nil, fmt.Errorf("hosts[%d]: null host", i)
		}
		if v := h.ReadOnlyValue; v.Kind != 0 {
			if v.ShortTag() != "!!bool" || v.Decode(&h.ReadOnly) != nil {
				return nil, fmt.Errorf("hosts[%d]: read_only must be boolean", i)
			}
		}
		hosts[i] = h.Host
		if h.ID == "." || h.ID == ".." || strings.TrimSpace(h.ID) == "" || h.ID != strings.TrimSpace(h.ID) || seen[h.ID] {
			return nil, fmt.Errorf("hosts[%d]: missing, invalid or duplicate id", i)
		}
		seen[h.ID] = true
		if err := h.validate(opts); err != nil {
			return nil, fmt.Errorf("hosts[%d]: %w", i, err)
		}
	}
	return hosts, nil
}

func (h Host) validate(opts Options) error {
	if h.Mode != "standalone" && h.Mode != "cluster" {
		return errors.New("mode must be standalone or cluster")
	}
	switch h.Transport {
	case "unix":
		if !filepath.IsAbs(h.UnixSocket) || h.Endpoint != "" || h.TLS != nil {
			return errors.New("unix requires an absolute unix_socket and no endpoint or TLS settings")
		}
		return nil
	case "tls":
		u, err := url.Parse(h.Endpoint)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return errors.New("endpoint must be an HTTPS origin")
		}
		if u.Port() != "" || strings.HasSuffix(u.Host, ":") {
			port, err := strconv.ParseUint(u.Port(), 10, 16)
			if err != nil || port == 0 {
				return errors.New("endpoint port must be in 1..65535")
			}
		}
		if h.UnixSocket != "" || h.TLS == nil {
			return errors.New("tls requires TLS settings and no unix_socket")
		}
		return h.TLS.validate(opts)
	default:
		return errors.New("transport must be unix or tls")
	}
}

func (c TLS) validate(opts Options) error {
	if (c.CAFile == "") == (c.ServerFingerprint == "") {
		return errors.New("specify exactly one of ca_file and server_fingerprint")
	}
	if c.CAFile != "" {
		if err := checkFile(c.CAFile, "ca_file", false); err != nil {
			return err
		}
	} else if b, err := hex.DecodeString(c.ServerFingerprint); err != nil || len(b) != 32 {
		return errors.New("server_fingerprint must be a hex SHA-256 digest")
	}
	if err := checkFile(c.ClientCertFile, "client_cert_file", false); err != nil {
		return err
	}
	return checkFile(c.ClientKeyFile, "client_key_file", !opts.DevAllowInsecureKeyPermissions)
}

func checkFile(path, field string, strictKey bool) error {
	_, err := credential(path, field, strictKey, false)
	return err
}

// ReadCredentials rechecks the same descriptors used to read mounted secrets.
func (c TLS) ReadCredentials(opts Options) (cert, key, ca string, err error) {
	cert, err = credential(c.ClientCertFile, "client_cert_file", false, true)
	if err != nil {
		return "", "", "", err
	}
	if c.CAFile != "" {
		ca, err = credential(c.CAFile, "ca_file", false, true)
		if err != nil {
			return "", "", "", err
		}
	}
	key, err = credential(c.ClientKeyFile, "client_key_file", !opts.DevAllowInsecureKeyPermissions, true)
	return
}

func credential(path, field string, strictKey, read bool) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be an absolute path", field)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("cannot open %s", field)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must reference a regular file", field)
	}
	if strictKey && info.Mode()&^0600 != 0 {
		return "", errors.New("client_key_file permissions must be 0600 or stricter")
	}
	if info.Mode().Perm()&0444 == 0 {
		return "", fmt.Errorf("%s is not readable", field)
	}
	if !read {
		return "", nil
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) == 0 || len(data) > limit {
		return "", fmt.Errorf("cannot read %s", field)
	}
	return string(data), nil
}
