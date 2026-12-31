package config

import (
	"os"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

// EnvSaltKey is the environment variable with the key the ids of the stored responses are encrypted
// with (LiteLLM's), the master key when it is unset.
const EnvSaltKey = "LITELLM_SALT_KEY"

// VectorStores returns which vector stores the callers may name.
func (c *Config) VectorStores() responseid.VectorStores {
	deny := c.GeneralSettings.VectorStoreDenyByDefault
	return responseid.VectorStores{Open: deny != nil && !bool(*deny)}
}

// ResponseIDs returns how the ids of the stored responses are protected, and a warning when
// EnvSaltKey is set to nothing: LiteLLM encrypts with the empty string then, which anyone can, and
// this proxy with the master key.
func (c *Config) ResponseIDs() (s responseid.Settings, warning string) {
	g := c.GeneralSettings
	algorithm, _ := g.EncryptionAlgorithm.(string)
	s = responseid.Settings{
		SigningKeys:    c.MasterKeys(),
		AESGCM:         strings.EqualFold(algorithm, "aes-256-gcm"),
		Disabled:       bool(g.DisableResponseIDSecurity),
		AllowUnmanaged: bool(g.AllowUnmanagedResponseIDs),
		DenyFiles:      bool(g.FileDenyByDefault),
	}
	if salt, ok := os.LookupEnv(EnvSaltKey); salt != "" {
		s.SigningKeys = []string{salt}
	} else if ok {
		warning = EnvSaltKey + " is empty, so it is not used: the ids of the stored responses are encrypted with the master key"
	}
	return s, warning
}
