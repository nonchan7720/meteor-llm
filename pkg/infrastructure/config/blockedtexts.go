package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
)

// saltKeyVariable is the environment variable with the key LiteLLM encrypts what it stores with.
const saltKeyVariable = "LITELLM_SALT_KEY"

// IDSecret is the secret of the ids that logs have in place of those clients choose, for the instances of a proxy to
// give a session the same: that of LITELLM_SALT_KEY, empty without it.
func (*Config) IDSecret() string { return os.Getenv(saltKeyVariable) }

// SealingKey is the secret that the texts of calls are encrypted with where they are kept or written: those that
// guardrails refuse in the database, and those of the process's own output. It is that of LITELLM_SALT_KEY, else
// the first master key, and empty with neither; warning says when the variable is set to nothing.
func (c *Config) SealingKey() (secret, warning string) {
	salt, set := os.LookupEnv(saltKeyVariable)
	if salt != "" {
		return salt, ""
	}
	if set {
		warning = saltKeyVariable + " is empty, so it is not used: the texts of the log and those guardrails block are encrypted with the master key"
	}
	if keys := c.MasterKeys(); len(keys) > 0 {
		secret = keys[0]
	}
	return secret, warning
}

// UnsealingKeys are the secrets that SealingKey is or was, as far as the config and the environment say.
func (c *Config) UnsealingKeys() []string {
	return append([]string{os.Getenv(saltKeyVariable)}, c.MasterKeys()...)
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
	_, model, _ := strings.Cut(name, "/")
	return c.CostMap().Row(name) != nil || c.CostMap().Row(model) != nil
}

// How long the blocked texts are kept, and how often the older ones are deleted, when the config does not say.
const (
	defaultBlockedTextsPeriod   = "30d"
	defaultBlockedTextsInterval = "1d"
)

// BlockedTextsRetention is how long the texts guardrails blocked are kept.
func (c *Config) BlockedTextsRetention() (blockedtext.Retention, error) {
	g := c.GeneralSettings
	period, periodErr := retention("maximum_blocked_texts_retention_period", g.MaximumBlockedTextsRetentionPeriod, defaultBlockedTextsPeriod, true)
	interval, intervalErr := retention("maximum_blocked_texts_retention_interval", g.MaximumBlockedTextsRetentionInterval, defaultBlockedTextsInterval, false)
	if err := errors.Join(periodErr, intervalErr); err != nil {
		return blockedtext.Retention{}, err
	}
	return blockedtext.Retention{
		Before: func(now time.Time) time.Time { return now.Add(-period(now)) },
		Every:  interval(time.Now()),
	}, nil
}

// retention reads the duration v of the setting name, written as LiteLLM's ("30d", "12h", "1mo", "weekly", ...),
// unset when it is not written; a number is days where days says so. It is how long the duration is from a
// time on: a month is a calendar month.
func retention(name string, v any, unset string, days bool) (func(from time.Time) time.Duration, error) {
	var duration string
	switch n := v.(type) {
	case nil:
		duration = unset
	case string:
		duration = n
	case int:
		if !days {
			return nil, fmt.Errorf("general_settings.%s: %d has no unit (write %q for days)", name, n, strconv.Itoa(n)+"d")
		}
		duration = strconv.Itoa(n) + "d"
	default:
		return nil, fmt.Errorf("general_settings.%s: %v is not a duration such as %q", name, v, unset)
	}
	length := func(from time.Time) (time.Duration, error) {
		end, err := apikey.ExpiresAfter(from, duration)
		return end.Sub(from), err
	}
	if d, err := length(time.Now()); err != nil {
		return nil, fmt.Errorf("general_settings.%s: %q is not a duration such as %q: %w", name, duration, unset, err)
	} else if d <= 0 {
		return nil, fmt.Errorf("general_settings.%s: %q is no time at all", name, duration)
	}
	return func(from time.Time) time.Duration {
		d, err := length(from)
		if err != nil {
			// the duration ends past the last year there is: keep everything
			return 1<<63 - 1
		}
		return d
	}, nil
}
