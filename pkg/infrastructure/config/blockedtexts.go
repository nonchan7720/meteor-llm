package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// saltKeyVariable is the environment variable with the key LiteLLM encrypts what it stores with.
const saltKeyVariable = "LITELLM_SALT_KEY"

// IDSecret is the secret of the ids that logs have in place of those clients choose, for the instances of a proxy to
// give a session the same: that of LITELLM_SALT_KEY, empty without it.
func (*Config) IDSecret() string {
	salt, _ := saltKey()
	return salt
}

// saltKey is LITELLM_SALT_KEY, and whether it is set to nothing: blanks are no key.
func saltKey() (salt string, blank bool) {
	salt, set := os.LookupEnv(saltKeyVariable)
	if strings.TrimSpace(salt) == "" {
		return "", set
	}
	return salt, false
}

// SealingKey is the secret that the texts of calls are encrypted with where they are kept or written: those that
// guardrails refuse in the database, and those of the process's own output. It is that of LITELLM_SALT_KEY, else
// the first master key, and empty with neither; warning says when the variable is set to nothing.
func (c *Config) SealingKey() (secret, warning string) {
	salt, blank := saltKey()
	if salt != "" {
		return salt, ""
	}
	if blank {
		warning = saltKeyVariable + " is empty, so it is not used: the texts of the log and those guardrails block are encrypted with the master key"
	}
	if keys := c.MasterKeys(); len(keys) > 0 {
		secret = keys[0]
	}
	return secret, warning
}

// UnsealingKeys are the secrets that SealingKey is or was, as far as the config and the environment say.
func (c *Config) UnsealingKeys() []string {
	salt, _ := saltKey()
	return append([]string{salt}, c.MasterKeys()...)
}

// KnowsModel reports whether name is a model of the config, a group's name or a deployment's, or of the cost map,
// with or without its provider: a name that nobody but them chose.
func (c *Config) KnowsModel(name string) bool {
	if name == "" {
		return false
	}
	for _, m := range c.ModelList {
		_, model, _ := strings.Cut(m.LiteLLMParams.Model, "/")
		if name == m.ModelName || name == m.LiteLLMParams.Model || name == model {
			return true
		}
	}
	provider, model, _ := strings.Cut(name, "/")
	return c.CostMap().Row(name) != nil || slices.Contains(providers, llm.Provider(provider)) && c.CostMap().Row(model) != nil
}

// providers are what a model's name may start with: any other word before the / is one that somebody chose.
var providers = []llm.Provider{llm.ProviderOpenAI, llm.ProviderAnthropic, llm.ProviderBedrock, llm.ProviderAzure, llm.ProviderTypeSafe}

// How long the blocked texts are kept, and how often the older ones are deleted, when the config does not say.
const (
	defaultBlockedTextsPeriod   = "30d"
	defaultBlockedTextsInterval = "1d"
)

// BlockedTextsRetention is how long the texts guardrails blocked are kept.
func (c *Config) BlockedTextsRetention() (blockedtext.Retention, error) {
	g := c.GeneralSettings
	period, _, periodErr := retention("maximum_blocked_texts_retention_period", g.MaximumBlockedTextsRetentionPeriod, defaultBlockedTextsPeriod, true)
	_, every, intervalErr := retention("maximum_blocked_texts_retention_interval", g.MaximumBlockedTextsRetentionInterval, defaultBlockedTextsInterval, false)
	if err := errors.Join(periodErr, intervalErr); err != nil {
		return blockedtext.Retention{}, err
	}
	return blockedtext.Retention{
		Until: func(at time.Time) time.Time {
			// zero, never, when it is past the last year there is
			end, _ := apikey.ExpiresAfter(at, period)
			return end
		},
		Every: time.Until(every),
	}, nil
}

// durationForm is a duration that is read whole: apikey.ExpiresAfter reads the start of it, as LiteLLM does, which
// would delete the texts of "2w3d" after two weeks.
var durationForm = regexp.MustCompile(`^(\d+(mo|[smhdw])|\s*(?i:hourly|daily|weekly|monthly)\s*)$`)

// retention reads the duration v of the setting name, one number and unit as LiteLLM writes them ("30d", "12h", "1mo",
// "weekly", ...), unset when it is not written; a number is days where days says so. end is that long after now.
func retention(name string, v any, unset string, days bool) (duration string, end time.Time, err error) {
	switch n := v.(type) {
	case nil:
		duration = unset
	case string:
		duration = n
	case int:
		if !days {
			return "", end, fmt.Errorf("general_settings.%s: %d has no unit (write %q for days)", name, n, strconv.Itoa(n)+"d")
		}
		duration = strconv.Itoa(n) + "d"
	default:
		return "", end, fmt.Errorf("general_settings.%s: %v is not a duration such as %q", name, v, unset)
	}
	if !durationForm.MatchString(duration) {
		return "", end, fmt.Errorf("general_settings.%s: %q is not a duration such as %q", name, duration, unset)
	}
	now := time.Now()
	if end, err = apikey.ExpiresAfter(now, duration); err != nil {
		return "", end, fmt.Errorf("general_settings.%s: %q is not a duration such as %q: %w", name, duration, unset, err)
	}
	if !end.After(now) {
		return "", end, fmt.Errorf("general_settings.%s: %q is no time at all", name, duration)
	}
	return duration, end, nil
}
