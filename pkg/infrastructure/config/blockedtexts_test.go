package config_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestBlockedTextsKey(t *testing.T) {
	cfg := &config.Config{GeneralSettings: config.GeneralSettings{MasterKey: config.StringList{"sk-first", "sk-second"}}}
	for _, c := range []struct {
		name, salt, want string
		warned           bool
	}{
		{"salt key", "salt", "salt", false},
		{"empty salt key", "", "sk-first", true},
		{"blank salt key", " \t\n", "sk-first", true},
		{"salt key with a space", "salt ", "salt ", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LITELLM_SALT_KEY", c.salt)
			if got, warning := cfg.BlockedTextsKey(); got != c.want || (warning != "") != c.warned {
				t.Errorf("%q, warned %q", got, warning)
			}
			if got := cfg.IDSecret(); c.warned && got != "" || !c.warned && got != c.salt {
				t.Errorf("the ids have the key %q", got)
			}
		})
	}
}
