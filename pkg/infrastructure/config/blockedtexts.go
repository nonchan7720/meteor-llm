package config

import "os"

// saltKeyVariable is the environment variable with the key LiteLLM encrypts what it stores with.
const saltKeyVariable = "LITELLM_SALT_KEY"

// IDSecret is the secret of the ids that logs have in place of those clients choose, for the instances of a proxy to
// give a session the same: that of LITELLM_SALT_KEY, empty without it.
func (*Config) IDSecret() string { return os.Getenv(saltKeyVariable) }

// BlockedTextsKey is the secret that the texts guardrails refuse are encrypted with in the database: that of
// LITELLM_SALT_KEY, else the first master key; and a warning when the variable is set to nothing.
func (c *Config) BlockedTextsKey() (secret, warning string) {
	salt, set := os.LookupEnv(saltKeyVariable)
	if salt != "" {
		return salt, ""
	}
	if set {
		warning = saltKeyVariable + " is empty, so it is not used: the texts guardrails block are encrypted with the master key"
	}
	if keys := c.MasterKeys(); len(keys) > 0 {
		secret = keys[0]
	}
	return secret, warning
}
