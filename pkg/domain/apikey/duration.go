package apikey

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// durationAliases are the words LiteLLM's normalize_duration reads as durations.
var durationAliases = map[string]string{"hourly": "1h", "daily": "24h", "weekly": "7d", "monthly": "30d"}

// durationPattern is LiteLLM's: a number and a unit, read from the start of the string.
var durationPattern = regexp.MustCompile(`^(\d+)(mo|[smhdw]?)`)

// ErrInvalidDuration is the error of a duration that does not start with a number (LiteLLM's).
var ErrInvalidDuration = errors.New("Invalid duration format") //nolint:staticcheck // LiteLLM's message

// ErrDateOutOfRange is the error of a duration that ends past the year 9999 (Python's datetime).
var ErrDateOutOfRange = errors.New("date value out of range")

// unitSeconds are the lengths of the units of a fixed length.
var unitSeconds = map[string]int64{"s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800}

// maxTime is the last time Python's datetime holds.
var maxTime = time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)

// ExpiresAfter is when a key made at from with the duration ("30s", "10m", "2h", "30d", "1w", "1mo",
// "daily", ...) expires (LiteLLM's duration_in_seconds added to from). A number without a unit is an
// error, as in LiteLLM.
func ExpiresAfter(from time.Time, duration string) (time.Time, error) {
	normalized := duration
	if alias, ok := durationAliases[strings.ToLower(strings.TrimSpace(duration))]; ok {
		normalized = alias
	}
	m := durationPattern.FindStringSubmatch(normalized)
	if m == nil {
		return time.Time{}, ErrInvalidDuration
	}
	n, _ := new(big.Int).SetString(m[1], 10)
	if m[2] == "mo" {
		if !n.IsInt64() || n.Int64() > 12*10000 {
			return time.Time{}, ErrDateOutOfRange
		}
		return within(shiftMonths(from, int(n.Int64())))
	}
	unit, ok := unitSeconds[m[2]]
	if !ok {
		return time.Time{}, fmt.Errorf("Unsupported duration unit, passed duration: %s", duration) //nolint:staticcheck // LiteLLM's message
	}
	seconds := new(big.Int).Mul(n, big.NewInt(unit))
	// 10000 years of seconds fits; anything longer ends past the year 9999 from any time
	if !seconds.IsInt64() || seconds.Int64() > 10000*366*86400 {
		return time.Time{}, ErrDateOutOfRange
	}
	s := seconds.Int64()
	days, rest := s/86400, s%86400
	return within(from.AddDate(0, 0, int(days)).Add(time.Duration(rest) * time.Second))
}

func within(t time.Time) (time.Time, error) {
	if t.After(maxTime) {
		return time.Time{}, ErrDateOutOfRange
	}
	return t, nil
}

// shiftMonths is t moved by months calendar months, on the target month's last day at most.
func shiftMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	lastDay := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(t.Day(), lastDay)-1)
}
