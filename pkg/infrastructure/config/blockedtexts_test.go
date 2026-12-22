package config_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestSealingKey(t *testing.T) {
	cfg := &config.Config{GeneralSettings: config.GeneralSettings{MasterKey: config.StringList{"sk-first", "sk-second"}}}
	for _, c := range []struct {
		name, salt, want string
		warned           bool
	}{
		{"salt key", "salt", "salt", false},
		{"empty salt key", "", "sk-first", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LITELLM_SALT_KEY", c.salt)
			if got, warning := cfg.SealingKey(); got != c.want || (warning != "") != c.warned {
				t.Errorf("%q, warned %q", got, warning)
			}
			if got := cfg.UnsealingKeys(); !slices.Equal(got, []string{c.salt, "sk-first", "sk-second"}) {
				t.Errorf("keys to decrypt with %q", got)
			}
		})
	}
}

func TestBlockedTextsRetention(t *testing.T) {
	t.Setenv("RETENTION", "12h")
	const day = 24 * time.Hour
	now := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		settings         string
		period, interval time.Duration
		// fails is the setting that is refused
		fails string
	}{
		{"", 30 * day, day, ""},
		{"maximum_blocked_texts_retention_period: null", 30 * day, day, ""},
		{"maximum_blocked_texts_retention_period: 7d\n  maximum_blocked_texts_retention_interval: 6h", 7 * day, 6 * time.Hour, ""},
		{"maximum_blocked_texts_retention_period: 90", 90 * day, day, ""},
		{"maximum_blocked_texts_retention_period: weekly", 7 * day, day, ""},
		{"maximum_blocked_texts_retention_period: 1mo", 30 * day, day, ""},
		{"maximum_blocked_texts_retention_period: os.environ/RETENTION", 12 * time.Hour, day, ""},
		{"maximum_blocked_texts_retention_period: '90'", 0, 0, "period"},
		{"maximum_blocked_texts_retention_period: forever", 0, 0, "period"},
		{"maximum_blocked_texts_retention_period: ''", 0, 0, "period"},
		{"maximum_blocked_texts_retention_period: 0", 0, 0, "period"},
		{"maximum_blocked_texts_retention_period: -1d", 0, 0, "period"},
		{"maximum_blocked_texts_retention_period: true", 0, 0, "period"},
		{"maximum_blocked_texts_retention_interval: 1", 0, 0, "interval"},
		{"maximum_blocked_texts_retention_interval: 0s", 0, 0, "interval"},
	} {
		cfg, err := config.Load(write(t, "general_settings:\n  master_key: sk-x\n  "+c.settings+"\n"))
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), "maximum_blocked_texts_retention_"+c.fails) {
				t.Errorf("%s: %v", c.settings, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.settings, err)
			continue
		}
		r, err := cfg.BlockedTextsRetention()
		if err != nil || now.Sub(r.Before(now)) != c.period || r.Every != c.interval {
			t.Errorf("%s: %v every %v, %v", c.settings, now.Sub(r.Before(now)), r.Every, err)
		}
		if unsupported := cfg.UnsupportedKeys(); len(unsupported) != 0 {
			t.Errorf("%s: unsupported %v", c.settings, unsupported)
		}
	}
}

func TestKnowsModel(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte("model_list:\n  - {model_name: mine, litellm_params: {model: openai/own-model}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"mine": true, "openai/own-model": true, "own-model": true, "gpt-4o-2024-08-06": true, "openai/gpt-4o": true,
		"": false, "/": false, "openai/": false, "mine2": false, "sk-1234567890abcdef": false, "openai/sk-1234567890abcdef": false, "c2VjcmV0IHBsYW4=": false,
	} {
		if cfg.KnowsModel(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}
