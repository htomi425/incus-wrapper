package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

type session struct {
	User    User      `json:"user"`
	CSRF    string    `json:"csrf_token"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
}

type sessions interface {
	replace(oldID, newID string, s session) bool
	lookup(id string, now time.Time) (session, bool)
	revoke(id string)
}

type memory struct {
	mu   sync.Mutex
	data map[[32]byte]session
}

func newMemory() *memory        { return &memory{data: make(map[[32]byte]session)} }
func digest(id string) [32]byte { return sha256.Sum256([]byte(id)) }
func token() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func (m *memory) replace(oldID, newID string, s session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.data {
		if !s.Created.Before(v.Expires) {
			delete(m.data, k)
		}
	}
	delete(m.data, digest(oldID))
	if len(m.data) >= 4096 {
		return false
	}
	m.data[digest(newID)] = s
	return true
}
func (m *memory) lookup(id string, now time.Time) (session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := digest(id)
	s, ok := m.data[key]
	if !ok || !now.Before(s.Expires) {
		delete(m.data, key)
		return session{}, false
	}
	return s, true
}
func (m *memory) revoke(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, digest(id))
}

type window struct {
	until time.Time
	count int
}

// The dedicated proxy must overwrite X-Real-IP. Reject ambiguity rather
// than pooling all users into one quota when the proxy is misconfigured.
func (s *Service) clientIP(r *http.Request) (netip.Addr, bool) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	ip := peer.Addr().Unmap()
	if !s.opts.TrustedProxy.IsValid() {
		return ip, true
	}
	values := r.Header.Values("X-Real-IP")
	if ip != s.opts.TrustedProxy || len(values) != 1 {
		return netip.Addr{}, false
	}
	ip, err = netip.ParseAddr(values[0])
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func (s *Service) allowAttempt(ip netip.Addr) bool {
	ip = ip.Unmap()
	// IPv6 privacy addresses within the same subnet share one quota.
	if ip.Is6() {
		ip = netip.PrefixFrom(ip.WithZone(""), 64).Masked().Addr()
	}
	key := ip.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	w := s.attempts[key]
	if !now.Before(w.until) {
		if len(s.attempts) >= 4096 {
			for k, v := range s.attempts {
				if !now.Before(v.until) {
					delete(s.attempts, k)
				}
			}
			if len(s.attempts) >= 4096 {
				return false
			}
		}
		w = window{until: now.Add(time.Minute)}
	}
	if w.count >= 10 {
		return false
	}
	w.count++
	s.attempts[key] = w
	return true
}
