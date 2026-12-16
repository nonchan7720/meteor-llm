package callback

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
)

// Settings are the init params of a callback (`callback_settings.<name>` in the config, or
// `litellm_settings.s3_callback_params` for s3).
type Settings map[string]any

// Decode decodes the settings into out (a struct with json tags).
func (s Settings) Decode(out any) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Factory builds the callback registered under a name. logger receives the errors the callback
// cannot return (a failed upload in the background, ...).
type Factory func(settings Settings, logger *slog.Logger) (any, error)

// Number is a numeric setting that may also be written as a string, as a value taken from the
// environment is (LiteLLM converts with int() / float()).
type Number struct {
	v   float64
	set bool
}

// UnmarshalJSON reads a number or a numeric string; null leaves it unset.
func (n *Number) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*n = Number{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		s = string(b)
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return fmt.Errorf("not a number: %s", b)
	}
	*n = Number{v: v, set: true}
	return nil
}

// Set reports whether the setting was given.
func (n Number) Set() bool { return n.set }

// Float returns the value (0 if unset).
func (n Number) Float() float64 { return n.v }

// Int returns the value truncated to an int (0 if unset).
func (n Number) Int() int { return int(n.v) }

// Flag is a boolean setting that may also be written as a string ("true", "1", ...).
type Flag bool

// UnmarshalJSON reads a boolean or a string; any other string than a true one is false.
func (f *Flag) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case bool:
		*f = Flag(v)
	case string:
		*f = Flag(slices.Contains([]string{"true", "1", "yes", "on"}, strings.ToLower(strings.TrimSpace(v))))
	case float64:
		*f = v != 0
	default:
		*f = false
	}
	return nil
}

// Bool returns the value.
func (f Flag) Bool() bool { return bool(f) }
