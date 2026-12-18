// Package apikeytest is an apikey.Repository in memory, for tests.
package apikeytest

import (
	"context"
	"slices"
	"sync"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
)

// Memory is an apikey.Repository in memory.
type Memory struct {
	mu   sync.Mutex
	keys map[string]apikey.Key
	// Err, when set, is what every call returns.
	Err error
}

var _ apikey.Repository = (*Memory)(nil)

// New returns a Memory holding keys.
func New(keys ...apikey.Key) *Memory {
	m := &Memory{keys: map[string]apikey.Key{}}
	for _, k := range keys {
		m.keys[k.Token] = k
	}
	return m
}

func (m *Memory) aliasTaken(k apikey.Key) bool {
	for _, other := range m.keys {
		if k.KeyAlias != "" && other.KeyAlias == k.KeyAlias && other.Token != k.Token {
			return true
		}
	}
	return false
}

// Create stores a new key.
func (m *Memory) Create(_ context.Context, k apikey.Key) error {
	return m.put(k)
}

// Get returns the key with the token.
func (m *Memory) Get(_ context.Context, token string) (apikey.Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return apikey.Key{}, m.Err
	}
	k, ok := m.keys[token]
	if !ok {
		return apikey.Key{}, apikey.ErrNotFound
	}
	return k, nil
}

// Update makes the change to the key with the token.
func (m *Memory) Update(_ context.Context, token string, c apikey.Change) (apikey.Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return apikey.Key{}, m.Err
	}
	k, stored := m.keys[token]
	if !stored {
		return apikey.Key{}, apikey.ErrNotFound
	}
	k = c.Apply(k)
	if m.aliasTaken(k) {
		return apikey.Key{}, apikey.ErrAliasTaken
	}
	m.keys[token] = k
	return k, nil
}

// put stores a new key.
func (m *Memory) put(k apikey.Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	if _, stored := m.keys[k.Token]; stored || m.aliasTaken(k) {
		return apikey.ErrAliasTaken
	}
	m.keys[k.Token] = k
	return nil
}

// Delete removes the keys with the tokens and returns those that were stored.
func (m *Memory) Delete(_ context.Context, tokens []string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	var deleted []string
	for _, t := range tokens {
		if _, ok := m.keys[t]; ok {
			delete(m.keys, t)
			deleted = append(deleted, t)
		}
	}
	return deleted, nil
}

// List returns the keys the filter selects, in its order, and how many there are in all.
func (m *Memory) List(_ context.Context, f apikey.Filter) ([]apikey.Key, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, 0, m.Err
	}
	var out []apikey.Key
	for _, k := range m.keys {
		if f.Matches(k) {
			out = append(out, k)
		}
	}
	order := f.Order
	if len(order) == 0 {
		order = apikey.DefaultOrder
	}
	// the store breaks ties by token
	order = append(slices.Clone(order), apikey.Order{Field: apikey.OrderToken})
	slices.SortFunc(out, func(a, b apikey.Key) int { return apikey.Compare(a, b, order) })
	total := len(out)
	out = out[min(f.Offset, total):]
	if f.Limit > 0 {
		out = out[:min(f.Limit, len(out))]
	}
	return out, total, nil
}
