// Package keylock is a set of mutexes by key.
package keylock

import "sync"

// Map locks keys apart from each other: who holds one key makes only those who want it wait. It keeps
// nothing of a key nobody holds or waits for. The zero value is ready to use.
type Map struct {
	mu    sync.Mutex
	locks map[string]*lock
}

type lock struct {
	mu sync.Mutex
	// users are those who hold the key or wait for it
	users int
}

// Lock locks key and returns what unlocks it.
func (m *Map) Lock(key string) (unlock func()) {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*lock{}
	}
	l := m.locks[key]
	if l == nil {
		l = &lock{}
		m.locks[key] = l
	}
	l.users++
	m.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		m.mu.Lock()
		defer m.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(m.locks, key)
		}
	}
}
