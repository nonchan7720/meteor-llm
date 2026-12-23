// Package responsecache keeps the proxy's cached responses: in the process (LiteLLM's
// InMemoryCache) or in Redis with an in-process layer over it (RedisCache under LLMCachingHandler's
// DualCache).
package responsecache

import (
	"context"
	"math"
	"sync"
	"time"

	domain "github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

// InMemoryCache's limits. (Its limit on an item's size, 1 MiB, measures the entry's dict without what
// it refers to, so no entry reaches it.)
const (
	// MemoryMaxEntries is how many entries the process keeps (max_size_in_memory).
	MemoryMaxEntries = 200
	// MemoryTTL is how long an entry is kept when nothing names a ttl (default_ttl).
	MemoryTTL = 600 * time.Second
)

// Memory keeps entries in the process, as LiteLLM's InMemoryCache does: at most MemoryMaxEntries,
// each until its ttl ends, evicting the expired entries first and then the ones that expire
// soonest.
type Memory struct {
	mu         sync.Mutex
	entries    map[string]memoryEntry
	maxEntries int
	seq        int
	now        func() time.Time
}

type memoryEntry struct {
	value []byte
	// expires is the time the entry expires, in Unix seconds, when expiring is set: an entry whose ttl
	// could not be read has none. NaN never comes.
	expires  float64
	expiring bool
	// seq orders the entries as they were first kept
	seq int
}

// tracked reports whether the entry has an expiry to be evicted by.
func (e memoryEntry) tracked() bool { return e.expiring && !math.IsNaN(e.expires) }

// NewMemory is an empty in-process store.
func NewMemory() *Memory {
	return &Memory{entries: map[string]memoryEntry{}, maxEntries: MemoryMaxEntries, now: time.Now}
}

// unix is the time in seconds, as Python's time.time().
func (m *Memory) unix() float64 { return float64(m.now().UnixMicro()) / 1e6 }

// Get returns the value under key, if it has not expired.
func (m *Memory) Get(_ context.Context, key string, _ domain.TTL) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		return nil, false, nil
	}
	if e.expiring && m.unix() > e.expires {
		delete(m.entries, key)
		return nil, false, nil
	}
	return e.value, true, nil
}

// Set keeps a value (set_cache). A live entry keeps its expiry unless the ttl replaces it. A ttl
// that cannot be read is an error, and leaves the value with no expiry: it stays until it is
// written again or evicted.
func (m *Memory) Set(_ context.Context, w domain.Write) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.unix()
	m.evict(now)
	e, ok := m.entries[w.Key]
	if !ok {
		m.seq++
		e.seq = m.seq
	}
	e.value = w.Value
	m.entries[w.Key] = e
	if e.expiring && !(e.expires < now) && !w.TTL.Replace {
		return nil
	}
	seconds, err := w.TTL.InProcess(MemoryTTL)
	if err != nil {
		return err
	}
	e.expires, e.expiring = now+seconds, true
	m.entries[w.Key] = e
	return nil
}

// evict drops the expired entries, then the ones that expire soonest until there is room for one
// more; the ones that never expire, the oldest first, once no other is left (evict_cache).
func (m *Memory) evict(now float64) {
	for k, e := range m.entries {
		if e.tracked() && e.expires <= now {
			delete(m.entries, k)
		}
	}
	for len(m.entries) >= m.maxEntries {
		var next string
		var at memoryEntry
		for k, e := range m.entries {
			if next == "" || sooner(e, at) {
				next, at = k, e
			}
		}
		delete(m.entries, next)
	}
}

// sooner reports whether a is evicted before b.
func sooner(a, b memoryEntry) bool {
	switch {
	case a.tracked() != b.tracked():
		return a.tracked()
	case a.tracked() && a.expires != b.expires:
		return a.expires < b.expires
	}
	return a.seq < b.seq
}
