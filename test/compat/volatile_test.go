//go:build compat

package compat_test

import "testing"

// TestVolatileTime: Python's isoformat() leaves the fraction out when a time has no microseconds, so
// a time with six fraction digits and one without are the same format; milliseconds are not.
func TestVolatileTime(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		same bool
	}{
		{"2026-12-16T17:01:02+00:00", "2026-12-16T17:01:02.123456+00:00", true},
		{"2026-12-16T17:01:02Z", "2026-12-16T17:01:02.000001Z", true},
		{"2026-12-16 17:01:02", "2026-12-16 17:01:02.5", false},
		{"2026-12-16T17:01:02.123+00:00", "2026-12-16T17:01:02.123456+00:00", false},
		{"2026-12-16T17:01:02Z", "2026-12-16T17:01:02+00:00", false},
	} {
		if got := volatileValue(tt.a) == volatileValue(tt.b); got != tt.same {
			t.Errorf("%s vs %s: same = %v (%s, %s)", tt.a, tt.b, got, volatileValue(tt.a), volatileValue(tt.b))
		}
	}
}
