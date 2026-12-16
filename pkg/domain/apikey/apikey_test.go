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
