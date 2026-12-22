package keylock

import (
	"sync"
	"testing"
)

func TestMap(t *testing.T) {
	t.Parallel()
	var m Map
	unlockA := m.Lock("a")
	// another key is free meanwhile
	m.Lock("b")()
	n, held := 0, make(chan struct{})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			defer m.Lock("a")()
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
