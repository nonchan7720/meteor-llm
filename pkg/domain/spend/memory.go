package spend

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// Memory is a Repository in the process: what a proxy without a database counts against (lost on
// restart).
type Memory struct {
	mu     sync.Mutex
	limits map[Scope]Limit
	spends map[Scope]Spend
	// applied are the batches applied, by ID, and when
	applied map[string]time.Time
}

var _ Repository = (*Memory)(nil)

// NewMemory returns an empty Memory.
func NewMemory() *Memory {
	return &Memory{limits: map[Scope]Limit{}, spends: map[Scope]Spend{}, applied: map[string]time.Time{}}
}

func (m *Memory) SetLimit(_ context.Context, l Limit) (Limit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := Scope{Key: l.Key, Value: l.Value}
	now := l.UpdatedAt
	if now.IsZero() {
		now = time.Now()
	}
	l.UpdatedAt = now.UTC()
	if old, ok := m.limits[k]; ok {
		l.CreatedAt = old.CreatedAt
	} else {
		l.CreatedAt = l.UpdatedAt
	}
	m.limits[k] = l
	return l, nil
}

func (m *Memory) DeleteLimit(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := Scope{Key: key, Value: value}
	if _, ok := m.limits[k]; !ok {
		return ErrNotFound
	}
	delete(m.limits, k)
	return nil
}

func (m *Memory) Limits(_ context.Context, scopes []Scope) ([]Limit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.limitsOf(scopes), nil
}

func (m *Memory) limitsOf(scopes []Scope) []Limit {
	var out []Limit
	seen := map[Scope]bool{}
	for _, s := range scopes {
		for _, k := range []Scope{s, {Key: s.Key}} {
			if l, ok := m.limits[k]; ok && !seen[k] {
				seen[k] = true
				out = append(out, l)
			}
		}
	}
	return out
}

func (m *Memory) ListLimits(_ context.Context, f Filter) ([]Limit, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Limit
	for k, l := range m.limits {
		if f.match(k) {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b Limit) int { return compareScope(Scope{a.Key, a.Value}, Scope{b.Key, b.Value}) })
	return pageOf(out, f), len(out), nil
}

func (m *Memory) AddSpend(_ context.Context, s Scope, amount float64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(s, amount, now)
	return nil
}

func (m *Memory) Apply(_ context.Context, b Tally) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(m.applied, func(_ string, at time.Time) bool { return now.Sub(at) > MaxDelivered })
	if _, ok := m.applied[b.ID]; ok {
		return nil
	}
	m.applied[b.ID] = now
	for _, a := range b.Amounts {
		m.add(a.Scope(), a.Amount, b.At)
	}
	return nil
}

func (m *Memory) add(s Scope, amount float64, now time.Time) {
	now = now.UTC()
	l, _ := Effective(m.limitsOf([]Scope{s}), s)
	sp, ok := m.spends[s]
	if ok && sp.Cleared(now) {
		return
	}
	switch {
	case !ok || (sp.ResetAt != nil && !now.Before(*sp.ResetAt)):
		sp = Spend{Scope: s, Amount: amount, ResetAt: NextReset(now, l.BudgetDuration), ClearedAt: sp.ClearedAt}
	default:
		sp.Amount += amount
		if sp.ResetAt == nil {
			sp.ResetAt = NextReset(now, l.BudgetDuration)
		}
	}
	sp.UpdatedAt = now
	m.spends[s] = sp
}

func (m *Memory) Spends(_ context.Context, scopes []Scope) ([]Spend, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Spend
	for _, s := range scopes {
		if sp, ok := m.spends[s]; ok {
			out = append(out, sp)
		}
	}
	return out, nil
}

func (m *Memory) ListSpends(_ context.Context, f Filter) ([]Spend, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Spend
	for k, s := range m.spends {
		if f.match(k) {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b Spend) int { return compareScope(a.Scope, b.Scope) })
	return pageOf(out, f), len(out), nil
}

func (m *Memory) ResetSpend(_ context.Context, s Scope, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sp, ok := m.spends[s]
	if !ok {
		return ErrNotFound
	}
	cleared := now.UTC()
	sp.Amount, sp.ResetAt, sp.ClearedAt, sp.UpdatedAt = 0, nil, &cleared, cleared
	m.spends[s] = sp
	return nil
}

func (f Filter) match(s Scope) bool {
	return (f.Key == "" || f.Key == s.Key) && (f.Value == "" || f.Value == s.Value)
}

func compareScope(a, b Scope) int {
	return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Value, b.Value))
}

func pageOf[T any](rows []T, f Filter) []T {
	if f.Size <= 0 {
		return rows
	}
	start := (max(f.Page, 1) - 1) * f.Size
	if start >= len(rows) {
		return nil
	}
	return rows[start:min(start+f.Size, len(rows))]
}
