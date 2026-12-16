package apikey_test

import (
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
)

func TestHash(t *testing.T) {
	// LiteLLM's hash_token: SHA-256, hex
	if got := apikey.Hash("sk-1234"); got != "88dc28d0f030c55ed4ab77ed8faf098196cb1c05df778539800c9f1243fe6b4b" {
		t.Errorf("Hash = %s", got)
	}
}

func TestAbbreviate(t *testing.T) {
	// LiteLLM's abbreviate_api_key
	for key, want := range map[string]string{"sk-abcdefghijklmnop": "sk-...mnop", "sk-short": "sk-..."} {
		if got := apikey.Abbreviate(key); got != want {
			t.Errorf("Abbreviate(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestExpired(t *testing.T) {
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
	from := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"30s":      from.Add(30 * time.Second),
		"45":       from.Add(45 * time.Second),
		"10m":      from.Add(10 * time.Minute),
		"2h":       from.Add(2 * time.Hour),
		"30d":      from.AddDate(0, 0, 30),
		"1w":       from.AddDate(0, 0, 7),
		"1mo":      time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC), // the month's last day, as dateutil's relativedelta
		"daily":    from.Add(24 * time.Hour),
		" Monthly": from.AddDate(0, 0, 30),
		"30dx":     from.AddDate(0, 0, 30), // re.match reads a prefix
	} {
		got, err := apikey.ExpiresAfter(from, in)
		if err != nil || got == nil || !got.Equal(want) {
			t.Errorf("ExpiresAfter(%q) = %v %v, want %v", in, got, err, want)
		}
	}
	for _, never := range []string{"", "-1"} {
		if got, err := apikey.ExpiresAfter(from, never); got != nil || err != nil {
			t.Errorf("ExpiresAfter(%q) = %v %v", never, got, err)
		}
	}
	for _, bad := range []string{"d", "x1d", "abc"} {
		if _, err := apikey.ExpiresAfter(from, bad); err == nil {
			t.Errorf("ExpiresAfter(%q) succeeded", bad)
		}
	}
}
