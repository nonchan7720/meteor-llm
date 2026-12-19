package spend

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is the error of a limit or a spend that is not stored.
var ErrNotFound = errors.New("not found")

// Filter selects the limits or spends a list returns; empty fields select all.
type Filter struct {
	Key, Value string
	// Page counts from 1; Size is the rows of a page (0: all).
	Page, Size int
}

// Repository stores the limits and the spends.
type Repository interface {
	// SetLimit stores the limit of its scope (or its key's default), replacing the one there was.
	SetLimit(ctx context.Context, l Limit) (Limit, error)
	// DeleteLimit deletes the limit of the scope (Value empty: the key's default).
	DeleteLimit(ctx context.Context, key, value string) error
	// Limits are the limits that may apply to the scopes: each scope's own and its key's default.
	Limits(ctx context.Context, scopes []Scope) ([]Limit, error)
	// ListLimits lists the limits, by key then value, and counts them all.
	ListLimits(ctx context.Context, f Filter) ([]Limit, int, error)

	// AddSpend adds amount to the scope's spend at now. A spend past its reset starts over from
	// amount; a spend under a budget with a duration is reset when the duration ends (counted from
	// its first spend, or its last reset). An amount spent before the spend was last reset by hand
	// (Spend.Cleared) is not added.
	AddSpend(ctx context.Context, s Scope, amount float64, now time.Time) error
	// Spends are the stored spends of the scopes.
	Spends(ctx context.Context, scopes []Scope) ([]Spend, error)
	// ListSpends lists the spends, by key then value, and counts them all.
	ListSpends(ctx context.Context, f Filter) ([]Spend, int, error)
	// ResetSpend sets the scope's spend to 0 at now: what was spent before now is not added to it
	// after (see AddSpend).
	ResetSpend(ctx context.Context, s Scope, now time.Time) error
	// Apply adds the tally's amounts at its time (see AddSpend), all or none, and once: a tally
	// whose ID was applied in the last MaxDelivered is not applied again.
	Apply(ctx context.Context, t Tally) error
}

// Effective is the limit that applies to the scope among limits: its own, else its key's default.
func Effective(limits []Limit, s Scope) (Limit, bool) {
	var def *Limit
	for i, l := range limits {
		if l.Key != s.Key {
			continue
		}
		if l.Value == s.Value {
			return l, true
		}
		if l.Value == "" {
			def = &limits[i]
		}
	}
	if def != nil {
		return *def, true
	}
	return Limit{}, false
}
