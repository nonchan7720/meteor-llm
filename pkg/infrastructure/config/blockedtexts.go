package config

import "os"

// saltKeyVariable is the environment variable with the key LiteLLM encrypts what it stores with.
const saltKeyVariable = "LITELLM_SALT_KEY"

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
