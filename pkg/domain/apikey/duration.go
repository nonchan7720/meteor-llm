package apikey

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// durationAliases are the words LiteLLM's normalize_duration reads as durations.
var durationAliases = map[string]string{"hourly": "1h", "daily": "24h", "weekly": "7d", "monthly": "30d"}

// durationPattern is LiteLLM's: a number and a unit, read from the start of the string.
var durationPattern = regexp.MustCompile(`^(\d+)(mo|[smhdw]?)`)

// ErrInvalidDuration is the error of a duration that is not a number and a unit.
var ErrInvalidDuration = errors.New("Invalid duration format") //nolint:staticcheck // LiteLLM's message

// ExpiresAfter is when a key made at from with the duration ("30s", "10m", "2h", "30d", "1w", "1mo",
// "daily", ...) expires (LiteLLM's duration_in_seconds); nil for "" and "-1", which never expire.
func ExpiresAfter(from time.Time, duration string) (*time.Time, error) {
	if duration == "" || duration == "-1" {
		return nil, nil
	}
	if alias, ok := durationAliases[strings.ToLower(strings.TrimSpace(duration))]; ok {
		duration = alias
	}
	m := durationPattern.FindStringSubmatch(duration)
	if m == nil {
		return nil, ErrInvalidDuration
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, ErrInvalidDuration
	}
	var t time.Time
	switch m[2] {
	case "", "s":
		t = from.Add(time.Duration(n) * time.Second)
	case "m":
		t = from.Add(time.Duration(n) * time.Minute)
	case "h":
		t = from.Add(time.Duration(n) * time.Hour)
	case "d":
		t = from.Add(time.Duration(n) * 24 * time.Hour)
	case "w":
		t = from.Add(time.Duration(n) * 7 * 24 * time.Hour)
	case "mo":
		t = shiftMonths(from, n)
	}
	return &t, nil
}

// shiftMonths is t moved by months calendar months, on the target month's last day at most.
func shiftMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	lastDay := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(t.Day(), lastDay)-1)
}
