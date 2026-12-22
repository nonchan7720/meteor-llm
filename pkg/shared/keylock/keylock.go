// Package keylock is a set of mutexes by key.
package keylock

import (
	"context"
	"sync"
)

// Map locks keys apart from each other: who holds one key makes only those who want it wait. It keeps
// nothing of a key nobody holds or waits for. The zero value is ready to use.
type Map struct {
	mu    sync.Mutex
	locks map[string]*lock
}

type lock struct {
	// held has an element while the key is held
	held chan struct{}
	// users are those who hold the key or wait for it
	users int
}

// Lock locks key and returns what unlocks it, or, when ctx ends before the key is free, ctx's error:
// the key is not locked then. A free key is locked whatever ctx is.
func (m *Map) Lock(ctx context.Context, key string) (unlock func(), err error) {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*lock{}
	}
	l := m.locks[key]
	if l == nil {
		l = &lock{held: make(chan struct{}, 1)}
		m.locks[key] = l
	}
	l.users++
	m.mu.Unlock()
	select {
	case l.held <- struct{}{}:
	default:
		select {
		case l.held <- struct{}{}:
		case <-ctx.Done():
			m.leave(key, l)
			return nil, ctx.Err()
		}
	}
	return func() {
		<-l.held
		m.leave(key, l)
	}, nil
}

// leave notes that one of the key's users is done with it.
func (m *Map) leave(key string, l *lock) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.users--; l.users == 0 {
		delete(m.locks, key)
	}
}
