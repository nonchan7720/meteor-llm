// Package responsecache keeps the proxy's cached responses: in the process (LiteLLM's
// InMemoryCache) or in Redis with an in-process layer over it (RedisCache under LLMCachingHandler's
// DualCache).
package responsecache

import (
	"context"
	"sync"
	"time"

	domain "github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

// InMemoryCache's limits.
const (
	// MemoryMaxEntries is how many entries the process keeps (max_size_in_memory).
	MemoryMaxEntries = 200
	// MemoryTTL is how long an entry is kept when the call names no ttl (default_ttl).
	MemoryTTL = 600 * time.Second
	// MemoryMaxValue is the largest value kept (MAX_SIZE_PER_ITEM_IN_MEMORY_CACHE_IN_KB).
	MemoryMaxValue = 1024 * 1024
)

// Memory keeps entries in the process, as LiteLLM's InMemoryCache does: at most MemoryMaxEntries,
// each until its ttl ends, evicting the expired entries first and then the ones that expire
// soonest.
type Memory struct {
	mu         sync.Mutex
	entries    map[string]memoryEntry
	maxEntries int
	ttl        time.Duration
	now        func() time.Time
}

type memoryEntry struct {
	value   []byte
	expires time.Time
}

// NewMemory is an empty in-process store whose entries live ttl by default (MemoryTTL for 0).
func NewMemory(ttl time.Duration) *Memory {
	if ttl <= 0 {
		ttl = MemoryTTL
	}
	return &Memory{entries: map[string]memoryEntry{}, maxEntries: MemoryMaxEntries, ttl: ttl, now: time.Now}
}

// Get returns the value under key, if it has not expired.
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		return nil, false, nil
	}
	if !m.now().Before(e.expires) {
		delete(m.entries, key)
		return nil, false, nil
	}
	return e.value, true, nil
}

// Set keeps value under key. A ttl of 0 keeps a live entry's expiry and gives a new one the
// default ttl; a ttl replaces the expiry (set_cache with replace_ttl).
func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	if len(value) > MemoryMaxValue {
		return domain.ErrTooLarge
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.evict(now)
	old, live := m.entries[key]
	live = live && now.Before(old.expires)
	expires := old.expires
	switch {
	case ttl > 0:
		expires = now.Add(ttl)
	case !live:
		expires = now.Add(m.ttl)
	}
	m.entries[key] = memoryEntry{value: value, expires: expires}
	return nil
}

// evict drops the expired entries, then the ones that expire soonest until there is room for one
// more (evict_cache).
func (m *Memory) evict(now time.Time) {
	for k, e := range m.entries {
		if !now.Before(e.expires) {
			delete(m.entries, k)
		}
	}
	for len(m.entries) >= m.maxEntries {
		var soonest string
		var at time.Time
		for k, e := range m.entries {
			if soonest == "" || e.expires.Before(at) {
				soonest, at = k, e.expires
			}
		}
		delete(m.entries, soonest)
	}
}
