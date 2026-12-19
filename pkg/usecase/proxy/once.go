package proxy

import "sync"

// recentSet remembers the last keys it was given, at most size of them.
type recentSet struct {
	mu    sync.Mutex
	seen  map[string]struct{}
	order []string
	next  int
}

func newRecentSet(size int) *recentSet {
	return &recentSet{seen: make(map[string]struct{}, size), order: make([]string, 0, size)}
}

// add remembers key: false when it remembered it already.
func (r *recentSet) add(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.seen[key]; ok {
		return false
	}
	r.seen[key] = struct{}{}
	if len(r.order) < cap(r.order) {
		r.order = append(r.order, key)
		return true
	}
	delete(r.seen, r.order[r.next])
	r.order[r.next] = key
	r.next = (r.next + 1) % len(r.order)
	return true
}
