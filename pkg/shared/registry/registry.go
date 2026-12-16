// Package registry maps names to factories, for the plug-in points the config names (guardrail types,
// callbacks).
package registry

import (
	"fmt"
	"maps"
	"slices"
	"sync"
)

// Registry maps names to factories of type F.
type Registry[F any] struct {
	kind      string
	mu        sync.RWMutex
	factories map[string]F
}

// New returns an empty registry; kind names what it holds in errors (e.g. "guardrail").
func New[F any](kind string) *Registry[F] {
	return &Registry[F]{kind: kind, factories: map[string]F{}}
}

// Register adds f under one or more names, replacing earlier ones.
func (r *Registry[F]) Register(f F, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		r.factories[n] = f
	}
}

// Names lists the registered names, sorted.
func (r *Registry[F]) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Sorted(maps.Keys(r.factories))
}

// Lookup returns the factory registered under name.
func (r *Registry[F]) Lookup(name string) (F, error) {
	r.mu.RLock()
	f, ok := r.factories[name]
	r.mu.RUnlock()
	if !ok {
		var zero F
		return zero, fmt.Errorf("unsupported %s %q (supported: %v)", r.kind, name, r.Names())
	}
	return f, nil
}
