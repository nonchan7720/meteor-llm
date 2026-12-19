package spend

import "time"

// HeldScopes is the number of scopes t holds a state of.
func HeldScopes(t *Tracker) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.scopes)
}

// Sweep drops the states t does not need at now, as its worker does on its own.
func Sweep(t *Tracker, now time.Time) { t.sweep(now) }
