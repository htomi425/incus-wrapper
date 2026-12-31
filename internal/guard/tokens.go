package guard

import (
	"crypto/rand"
	"crypto/sha256"
	"sync"
	"time"
)

// A snapshot name is an additional scope within the typed host/instance target.
type binding struct{ actor, host, project, action, target, snapshot string }
type confirmation struct {
	binding
	expires time.Time
}

const actorLimit = 32

type tokens struct {
	mu      sync.Mutex
	entries map[[32]byte]confirmation
	now     func() time.Time
	ttl     time.Duration
}

func (t *tokens) issue(b binding) (string, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	outstanding := 0
	for k, v := range t.entries {
		if !now.Before(v.expires) {
			delete(t.entries, k)
		} else if v.actor == b.actor {
			outstanding++
		}
	}
	if outstanding >= actorLimit || len(t.entries) >= 4096 {
		return "", time.Time{}
	}
	value := rand.Text()
	expires := now.Add(t.ttl)
	t.entries[sha256.Sum256([]byte(value))] = confirmation{b, expires}
	return value, expires
}

func (t *tokens) consume(value string, b binding) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := sha256.Sum256([]byte(value))
	c, ok := t.entries[key]
	if !ok || c.binding != b {
		return false
	}
	delete(t.entries, key)
	return t.now().Before(c.expires)
}
