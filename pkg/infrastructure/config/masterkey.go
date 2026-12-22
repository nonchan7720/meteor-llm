package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
)

// EnvPermitUnsafeMasterKey is the environment variable that lets the server start without a safe
// master key, as the general_settings of the same name does (both LiteLLM's).
const EnvPermitUnsafeMasterKey = "LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY"

const (
	generalSettingsKey  = "general_settings"
	permitUnsafeSetting = "dangerously_permit_weak_or_unset_master_key"
)

// knownMasterKeyHashes are the SHA-256 digests of the master keys anyone knows: the one LiteLLM's
// documentation shows (LiteLLM's PUBLICLY_KNOWN_MASTER_KEY_SHA256_DIGESTS).
var knownMasterKeyHashes = []string{"88dc28d0f030c55ed4ab77ed8faf098196cb1c05df778539800c9f1243fe6b4b"}

// CheckMasterKey reports whether a server may start with the master keys of c, as LiteLLM's
// master_key_boot_check does: without one it would accept every request, and with one anyone knows it
// would accept anyone. Where the settings permit that, for local development, the warning says what
// the server starts with instead.
func (c *Config) CheckMasterKey() (warning string, err error) {
	var problem, state string
	switch {
	case len(c.GeneralSettings.MasterKey) == 0:
		problem, state = "no master key is set, so every request would be accepted without authentication",
			"no master key, which accepts every request without authentication"
	case slices.ContainsFunc(c.GeneralSettings.MasterKey, func(k string) bool {
		return slices.Contains(knownMasterKeyHashes, apikey.Hash(k))
	}):
		problem, state = "the master key is a publicly known default", "a publicly known master key"
	default:
		return "", nil
	}
	if c.permitUnsafeMasterKey {
		return fmt.Sprintf("%s is on, so the server is starting with %s. Never run this outside local development.", permitUnsafeSetting, state), nil
	}
	return "", errors.New("refused to start: " + problem + ". Set general_settings.master_key or " + EnvMasterKey +
		` to a generated key ("sk-$(openssl rand -hex 32)"). For local development only, ` + EnvPermitUnsafeMasterKey +
		"=true or general_settings." + permitUnsafeSetting + ": true starts anyway")
}

// AllowsAnyone reports whether requests are accepted without a key: only with no master key and the
// setting that permits it.
func (c *Config) AllowsAnyone() bool {
	return c.permitUnsafeMasterKey && len(c.GeneralSettings.MasterKey) == 0
}

// permitsUnsafeMasterKey reads the permission from the environment and from the config before its
// os.environ/ values are replaced. LiteLLM takes only a true boolean, so the string "true" counts
// where an environment variable holds it and not where the config quotes it.
func permitsUnsafeMasterKey(root *yaml.Node) bool {
	if envTrue(EnvPermitUnsafeMasterKey) {
		return true
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return false
	}
	n := mappingValue(mappingValue(root.Content[0], generalSettingsKey), permitUnsafeSetting)
	if n == nil || n.Kind != yaml.ScalarNode {
		return false
	}
	if name, ok := strings.CutPrefix(n.Value, envPrefix); ok {
		return envTrue(name)
	}
	// written plain: PyYAML reads YAML 1.1's words as booleans too
	return n.Style == 0 && slices.Contains([]string{"true", "True", "TRUE", "yes", "Yes", "YES", "on", "On", "ON"}, n.Value)
}

// envTrue reports whether the environment variable is "true", the one word LiteLLM's str_to_bool
// takes for it.
func envTrue(name string) bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(name)), "true")
}

// mappingValue is the value of key in the mapping n, or nil. The last of a repeated key would win,
// but the decoder refuses one.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
