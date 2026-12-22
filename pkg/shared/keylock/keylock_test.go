package keylock

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func mustLock(t *testing.T, m *Map, key string) func() {
	t.Helper()
	unlock, err := m.Lock(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return unlock
}

func TestMap(t *testing.T) {
	t.Parallel()
	var m Map
	unlockA := mustLock(t, &m, "a")
	// another key is free meanwhile
	mustLock(t, &m, "b")()
	n, held := 0, make(chan struct{})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			unlock, err := m.Lock(context.Background(), "a")
			if err != nil {
				t.Error(err)
				return
			}
			defer unlock()
			select {
			case <-held:
			default:
				t.Error("a held key was locked")
			}
			n++
		})
	}
	close(held)
	unlockA()
	wg.Wait()
	if n != 50 {
		t.Errorf("%d of 50 locked the key", n)
	}
	if len(m.locks) != 0 {
		t.Errorf("%d keys kept", len(m.locks))
	}
}

// A wait ends with its context, and leaves the key to its holder and the others.
func TestMapGivesUp(t *testing.T) {
	t.Parallel()
	var m Map
	unlock := mustLock(t, &m, "a")
	ctx, cancel := context.WithCancel(t.Context())
	got := make(chan error)
	for range 10 {
		go func() {
			_, err := m.Lock(ctx, "a")
			got <- err
		}()
	}
	cancel()
	for range 10 {
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Errorf("the wait ended with %v", err)
		}
	}
	if l := m.locks["a"]; l == nil || l.users != 1 {
		t.Errorf("the key is held by %+v, want its holder alone", l)
	}
	unlock()
	// a free key is locked though the context ended
	free, err := m.Lock(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	free()
	if len(m.locks) != 0 {
		t.Errorf("%d keys kept", len(m.locks))
	}
}
