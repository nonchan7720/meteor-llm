package callback_test

import (
	"log/slog"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
)

func TestSettingsDecode(t *testing.T) {
	t.Parallel()
	var out struct {
		Retries callback.Number `json:"max_retries"`
		Delay   callback.Number `json:"retry_delay"`
		Unset   callback.Number `json:"unset"`
		Team    callback.Flag   `json:"team"`
		Key     callback.Flag   `json:"key"`
		Off     callback.Flag   `json:"off"`
		Name    string          `json:"name"`
	}
	s := callback.Settings{"max_retries": "3", "retry_delay": 0.5, "team": "true", "key": true, "off": "false", "name": "x"}
	if err := s.Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Retries.Int() != 3 || out.Delay.Float() != 0.5 || out.Unset.Set() || !out.Retries.Set() {
		t.Errorf("numbers: %+v", out)
	}
	if !out.Team.Bool() || !out.Key.Bool() || out.Off.Bool() || out.Name != "x" {
		t.Errorf("flags: %+v", out)
	}
	if err := (callback.Settings{"max_retries": "three"}).Decode(&out); err == nil {
		t.Error("a non-numeric string decoded as a number")
	}
}

func TestFactorySignature(t *testing.T) {
	t.Parallel()
	var f callback.Factory = func(callback.Settings, *slog.Logger) (any, error) { return nil, nil }
	if _, err := f(nil, slog.Default()); err != nil {
		t.Fatal(err)
	}
}
