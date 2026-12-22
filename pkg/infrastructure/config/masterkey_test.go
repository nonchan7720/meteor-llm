package config_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

// TestCheckMasterKey: the server starts only with a master key nobody else knows, unless the
// settings permit it. test/compat's TestMasterKeyBoot starts LiteLLM with the main ones.
func TestCheckMasterKey(t *testing.T) {
	const (
		permit = "  dangerously_permit_weak_or_unset_master_key: "
		unset  = "no master key is set"
		known  = "publicly known"
		// what the settings refer to
		anchors = "litellm_settings:\n  metadata: &permitted\n    dangerously_permit_weak_or_unset_master_key: &yes true\n    other: &quoted \"true\"\n"
	)
	for name, tc := range map[string]struct {
		settings string
		env      map[string]string
		refused  string // what the error says, "" when it starts
		warning  string
		anyone   bool
	}{
		"a generated key":             {settings: "  master_key: sk-1\n"},
		"a key from the environment":  {env: map[string]string{"LITELLM_MASTER_KEY": "sk-1"}},
		"no key":                      {refused: unset},
		"null":                        {settings: "  master_key: null\n", refused: unset},
		"the documented key":          {settings: "  master_key: sk-1234\n", refused: known},
		"the documented key, spaced":  {settings: "  master_key: ' sk-1234 '\n", refused: known},
		"the documented key, of two":  {settings: "  master_key: [sk-1, sk-1234]\n", refused: known},
		"the documented key, env":     {env: map[string]string{"LITELLM_MASTER_KEY": "sk-1234"}, refused: known},
		"permitted, no key":           {settings: permit + "true\n", warning: "no master key", anyone: true},
		"permitted, documented key":   {settings: "  master_key: sk-1234\n" + permit + "true\n", warning: known},
		"permitted, a generated key":  {settings: "  master_key: sk-1\n" + permit + "true\n"},
		"permitted by the env":        {env: map[string]string{config.EnvPermitUnsafeMasterKey: " TRUE "}, warning: "no master key", anyone: true},
		"permitted by an env ref":     {settings: permit + "os.environ/TEST_PERMIT\n", env: map[string]string{"TEST_PERMIT": "true"}, warning: "no master key", anyone: true},
		"permitted as YAML 1.1's yes": {settings: permit + "yes\n", warning: "no master key", anyone: true},
		"a quoted true":               {settings: permit + "\"true\"\n", refused: unset},
		"a tagged true":               {settings: permit + "!!bool true\n", warning: "no master key", anyone: true},
		"a quoted, tagged true":       {settings: permit + "!!bool \"true\"\n", warning: "no master key", anyone: true},
		"a true tagged a string":      {settings: permit + "!!str true\n", refused: unset},
		"an alias of a true":          {settings: "  <<: *permitted\n" + permit + "*yes\n", warning: "no master key", anyone: true},
		"an alias of a quoted true":   {settings: permit + "*quoted\n", refused: unset},
		"merged":                      {settings: "  <<: *permitted\n", warning: "no master key", anyone: true},
		"merged, then set to false":   {settings: "  <<: *permitted\n" + permit + "false\n", refused: unset},
		"false":                       {settings: permit + "false\n", refused: unset},
		"the env as 1":                {env: map[string]string{config.EnvPermitUnsafeMasterKey: "1"}, refused: unset},
		"an env ref to 1":             {settings: permit + "os.environ/TEST_PERMIT\n", env: map[string]string{"TEST_PERMIT": "1"}, refused: unset},
	} {
		t.Run(name, func(t *testing.T) {
			unsetenv(t, config.EnvMasterKey, config.EnvPermitUnsafeMasterKey)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := config.Parse([]byte(anchors + "general_settings:\n  cost_keys_header: x\n" + tc.settings))
			if err != nil {
				t.Fatal(err)
			}
			warning, err := cfg.CheckMasterKey()
			if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("err = %v, want %q", err, tc.refused)
			}
			if (warning == "") != (tc.warning == "") || !strings.Contains(warning, tc.warning) {
				t.Errorf("warning = %q, want %q", warning, tc.warning)
			}
			if err != nil && strings.Contains(err.Error(), "sk-1234") {
				t.Errorf("the error shows the key: %v", err)
			}
			if cfg.AllowsAnyone() != tc.anyone {
				t.Errorf("AllowsAnyone = %v", cfg.AllowsAnyone())
			}
			if keys := cfg.UnsupportedKeys(); slices.ContainsFunc(keys, func(k string) bool { return strings.HasSuffix(k, "master_key") }) {
				t.Errorf("unsupported: %v", keys)
			}
		})
	}
}

// unsetenv removes the variables from the environment for the test: one set to "" is not an unset one.
func unsetenv(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		// Setenv puts back what was set before the test
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}
