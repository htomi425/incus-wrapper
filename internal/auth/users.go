// Package auth provides local authentication and HTTP access controls.
package auth

import (
	"errors"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
	"golang.org/x/crypto/bcrypt"
)

type Role string

const (
	Viewer   Role = "viewer"
	Operator Role = "operator"
	Admin    Role = "admin"
)

type User struct {
	ID           string   `json:"id" yaml:"id"`
	Username     string   `json:"username" yaml:"username"`
	Role         Role     `json:"role" yaml:"role"`
	AllowedHosts []string `json:"allowed_hosts" yaml:"-"`
}

// AllowsHost distinguishes an omitted allowlist from an explicit empty list.
func (u User) AllowsHost(id string) bool {
	return id != "" && (u.AllowedHosts == nil || slices.Contains(u.AllowedHosts, id))
}

type account struct {
	User    `yaml:",inline"`
	Hash    string    `yaml:"password_hash"`
	Enabled bool      `yaml:"enabled"`
	Hosts   yaml.Node `yaml:"allowed_hosts"`
}

type Options struct {
	UsersFile         string
	TrustedProxy      netip.Addr
	PublicOrigin      string
	TTL               time.Duration
	OperatorCanDelete bool
}

var errInvalidUsers = errors.New("invalid users file: check the schema, roles, unique IDs, usernames and bcrypt hashes")
var bcryptFormat = regexp.MustCompile(`^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)

func loadUsers(path string) (map[string]account, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read users file")
	}
	var docs []struct {
		Users []*account `yaml:"users"`
	}
	if yaml.Load(data, &docs, yaml.WithAllDocuments(), yaml.WithKnownFields()) != nil || len(docs) != 1 || len(docs[0].Users) == 0 {
		return nil, errInvalidUsers
	}
	users := make(map[string]account)
	ids := make(map[string]bool)
	for _, a := range docs[0].Users {
		if a == nil || !validName(a.ID) || !validName(a.Username) || ids[a.ID] || users[a.Username].ID != "" {
			return nil, errInvalidUsers
		}
		if a.Role != Viewer && a.Role != Operator && a.Role != Admin {
			return nil, errInvalidUsers
		}
		cost, err := bcrypt.Cost([]byte(a.Hash))
		if err != nil || cost < 10 || cost > 14 || !bcryptFormat.MatchString(a.Hash) {
			return nil, errInvalidUsers
		}
		if a.Hosts.Kind != 0 {
			if a.Hosts.Kind != yaml.SequenceNode {
				return nil, errInvalidUsers
			}
			a.AllowedHosts = []string{}
			for _, node := range a.Hosts.Content {
				if node.ShortTag() != "!!str" || !validName(node.Value) {
					return nil, errInvalidUsers
				}
				a.AllowedHosts = append(a.AllowedHosts, node.Value)
			}
		}
		ids[a.ID] = true
		users[a.Username] = *a
	}
	return users, nil
}

func validName(s string) bool { return s != "" && strings.TrimSpace(s) == s }

func New(opts Options) (*Service, error) {
	if opts.TTL < time.Second {
		return nil, errors.New("session TTL must be at least one second")
	}
	s := &Service{opts: opts, store: newMemory(), now: time.Now, attempts: make(map[string]window), checks: make(chan struct{}, 4)}
	if opts.UsersFile == "" {
		return s, nil
	}
	origin, err := canonicalOrigin(opts.PublicOrigin)
	if err != nil {
		return nil, err
	}
	s.opts.PublicOrigin = origin
	s.opts.TrustedProxy = opts.TrustedProxy.Unmap()
	s.users, err = loadUsers(opts.UsersFile)
	if err != nil {
		return nil, err
	}
	// Use a real hash for the unknown-user path to avoid a fast negative response.
	for _, a := range s.users {
		s.dummy = a.Hash
		break
	}
	return s, nil
}
func (s *Service) Configured() bool { return len(s.users) > 0 }

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func canonicalOrigin(raw string) (string, error) {
	invalid := errors.New("public origin must be an HTTPS origin without a path")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#%") || strings.HasSuffix(u.Host, ":") {
		return "", invalid
	}
	host := strings.ToLower(u.Hostname())
	// Browsers discard a terminal dot for IPv4 but preserve it for DNS.
	bare := strings.TrimSuffix(host, ".")
	if ip, err := netip.ParseAddr(bare); err == nil {
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		// Reject legacy numeric host forms that browsers reinterpret as IPv4.
		labels := strings.Split(bare, ".")
		last := labels[len(labels)-1]
		if strings.Trim(last, "0123456789") == "" || (strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "") {
			return "", invalid
		}
		for _, label := range labels {
			if !dnsLabel.MatchString(label) {
				return "", invalid
			}
		}
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return "", invalid
		}
		if port != 443 {
			host += ":" + strconv.FormatUint(port, 10)
		}
	}
	return "https://" + host, nil
}
