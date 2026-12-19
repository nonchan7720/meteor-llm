package apikey_test

import (
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
)

func TestHash(t *testing.T) {
	t.Parallel()
	// LiteLLM's hash_token: SHA-256, hex
	if got := apikey.Hash("sk-1234"); got != "88dc28d0f030c55ed4ab77ed8faf098196cb1c05df778539800c9f1243fe6b4b" {
		t.Errorf("Hash = %s", got)
	}
}

func TestAbbreviate(t *testing.T) {
	t.Parallel()
	// LiteLLM's abbreviate_api_key
	for key, want := range map[string]string{"sk-abcdefghijklmnop": "sk-...mnop", "sk-short": "sk-..."} {
		if got := apikey.Abbreviate(key); got != want {
			t.Errorf("Abbreviate(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestExpired(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Second), now.Add(time.Hour)
	for _, tt := range []struct {
		expires *time.Time
		want    bool
	}{{nil, false}, {&past, true}, {&future, false}} {
		if got := (apikey.Key{ExpiresAt: tt.expires}).Expired(now); got != tt.want {
			t.Errorf("Expired(%v) = %v", tt.expires, got)
		}
	}
}

func TestExpiresAfter(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"30s":      from.Add(30 * time.Second),
		"10m":      from.Add(10 * time.Minute),
		"2h":       from.Add(2 * time.Hour),
		"30d":      from.AddDate(0, 0, 30),
		"1w":       from.AddDate(0, 0, 7),
		"1mo":      time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC), // the month's last day, as dateutil's relativedelta
		"daily":    from.Add(24 * time.Hour),
		" Monthly": from.AddDate(0, 0, 30),
		"30dx":     from.AddDate(0, 0, 30), // re.match reads a prefix
		// past what time.Duration holds (292 years), within Python's datetime
		"110000d": from.AddDate(0, 0, 110000),
	} {
		got, err := apikey.ExpiresAfter(from, in)
		if err != nil || !got.Equal(want) {
			t.Errorf("ExpiresAfter(%q) = %v %v, want %v", in, got, err, want)
		}
	}
	// LiteLLM's errors, which its /key routes answer with a 500
	for in, want := range map[string]string{
		"":                       "Invalid duration format",
		"-1":                     "Invalid duration format",
		"d":                      "Invalid duration format",
		"abc":                    "Invalid duration format",
		"45":                     "Unsupported duration unit, passed duration: 45",
		"3000000d":               "date value out of range",
		"99999999999999999999ss": "date value out of range",
		"200000mo":               "date value out of range",
	} {
		if _, err := apikey.ExpiresAfter(from, in); err == nil || err.Error() != want {
			t.Errorf("ExpiresAfter(%q) = %v, want %q", in, err, want)
		}
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	yes, no := true, false
	for _, tt := range []struct {
		k    apikey.Key
		want string
	}{
		{apikey.Key{}, apikey.StatusActive},
		{apikey.Key{Blocked: &no, ExpiresAt: &past}, apikey.StatusExpired},
		{apikey.Key{Blocked: &yes, ExpiresAt: &past}, apikey.StatusRevoked},
	} {
		if got := tt.k.Status(now); got != tt.want {
			t.Errorf("Status(%+v) = %s, want %s", tt.k, got, tt.want)
		}
	}
}

func TestFilterMatches(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	yes := true
	k := apikey.Key{Token: "abc", KeyAlias: "Prod-Key", UserID: "Alice", TeamID: "t1", ExpiresAt: &past}
	blocked := k
	blocked.Blocked = &yes
	for _, tt := range []struct {
		f    apikey.Filter
		k    apikey.Key
		want bool
	}{
		{apikey.Filter{}, k, true},
		{apikey.Filter{UserID: "Alice", TeamID: "t1", KeyAlias: "Prod-Key", Token: "abc"}, k, true},
		{apikey.Filter{UserID: "ali"}, k, false},
		{apikey.Filter{UserID: "ali", KeyAlias: "prod", Substring: true}, k, true},
		{apikey.Filter{KeyAliases: []string{"x", "Prod-Key"}}, k, true},
		// an empty alias names no key: [""] does not select every key
		{apikey.Filter{KeyAliases: []string{""}}, apikey.Key{}, false},
		{apikey.Filter{KeyAliases: []string{}}, k, false},
		{apikey.Filter{Search: "abc"}, k, true},
		{apikey.Filter{Search: "D-K"}, k, true},
		{apikey.Filter{Search: "ab"}, k, false},
		{apikey.Filter{Status: apikey.StatusExpired, Now: now}, k, true},
		{apikey.Filter{Status: apikey.StatusActive, Now: now}, k, false},
		{apikey.Filter{Status: apikey.StatusExpired, Now: now}, blocked, false},
		{apikey.Filter{Status: apikey.StatusRevoked, Now: now}, blocked, true},
		{apikey.Filter{Expires: apikey.StatusExpired, Now: now}, blocked, true},
		{apikey.Filter{Expires: apikey.StatusActive, Now: now}, apikey.Key{}, true},
	} {
		if got := tt.f.Matches(tt.k); got != tt.want {
			t.Errorf("%+v Matches(%+v) = %v", tt.f, tt.k, got)
		}
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	a := apikey.Key{Token: "a", KeyAlias: "z", CreatedAt: t0, ExpiresAt: &t1}
	b := apikey.Key{Token: "b", KeyAlias: "y", CreatedAt: t0}
	for _, tt := range []struct {
		orders []apikey.Order
		want   int
	}{
		{apikey.DefaultOrder, 1}, // same time: the larger token first
		{[]apikey.Order{{Field: apikey.OrderKeyAlias}}, 1},
		{[]apikey.Order{{Field: apikey.OrderExpires}}, -1},
		{[]apikey.Order{{Field: apikey.OrderExpires, Desc: true}}, -1}, // never expiring last either way
		{[]apikey.Order{{Field: apikey.OrderCreatedAt}}, 0},
	} {
		if got := apikey.Compare(a, b, tt.orders); got != tt.want {
			t.Errorf("Compare by %v = %d, want %d", tt.orders, got, tt.want)
		}
	}
}
