package config_test

import (
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestVectorStores(t *testing.T) {
	unsetenv(t, config.EnvMasterKey, config.EnvSaltKey)
	for setting, open := range map[string]bool{"": false, "true": false, "false": true, `"false"`: true, `"true"`: false, "null": false} {
		if setting != "" {
			setting = "\n  vector_store_deny_by_default: " + setting
		}
		cfg, err := config.Parse([]byte("general_settings:\n  master_key: sk-1" + setting))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.VectorStores(); got.Open != open || len(cfg.UnsupportedKeys()) != 0 {
			t.Errorf("%q: %+v, unsupported %v", setting, got, cfg.UnsupportedKeys())
		}
	}
	if _, err := config.Parse([]byte("general_settings:\n  vector_store_deny_by_default: [no]")); err == nil {
		t.Error("a value that is no boolean is read as one")
	}
}

func TestResponseIDs(t *testing.T) {
	unsetenv(t, config.EnvMasterKey, config.EnvSaltKey)
	parse := func(settings string) (responseid.Settings, string) {
		t.Helper()
		cfg, err := config.Parse([]byte("general_settings:\n  master_key: [sk-1, sk-2]\n" + settings))
		if err != nil {
			t.Fatal(err)
		}
		if keys := cfg.UnsupportedKeys(); len(keys) != 0 {
			t.Errorf("unsupported %v", keys)
		}
		return cfg.ResponseIDs()
	}
	check := func(settings string, want responseid.Settings, warns bool) {
		t.Helper()
		if got, warning := parse(settings); !reflect.DeepEqual(got, want) || (warning != "") != warns {
			t.Errorf("%q: %+v, warning %q", settings, got, warning)
		}
	}
	masters := []string{"sk-1", "sk-2"}
	check("", responseid.Settings{SigningKeys: masters}, false)
	check("  disable_responses_id_security: true\n  allow_unmanaged_response_ids: true\n  encryption_algorithm: AES-256-GCM\n",
		responseid.Settings{SigningKeys: masters, AESGCM: true, Disabled: true, AllowUnmanaged: true}, false)
	check("  file_deny_by_default: true\n", responseid.Settings{SigningKeys: masters, DenyFiles: true}, false)
	check("  disable_responses_id_security: \"false\"\n  encryption_algorithm: xsalsa20-poly1305\n", responseid.Settings{SigningKeys: masters}, false)
	t.Setenv(config.EnvSaltKey, "salt")
	check("", responseid.Settings{SigningKeys: []string{"salt"}}, false)
	t.Setenv(config.EnvSaltKey, "")
	check("", responseid.Settings{SigningKeys: masters}, true)
}
