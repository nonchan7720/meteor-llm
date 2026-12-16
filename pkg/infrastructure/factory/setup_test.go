package factory_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
)

type recorder struct {
	settings callback.Settings
}

func (r *recorder) LogSuccessEvent(context.Context, *callback.LogEvent) error { return nil }
func (r *recorder) LogFailureEvent(context.Context, *callback.LogEvent) error { return nil }

func TestGuardrails(t *testing.T) {
	cfg, err := config.Parse([]byte(`
guardrails:
  - guardrail_name: b
    litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: id, guardrailVersion: "1", aws_region_name: us-east-1, aws_access_key_id: a, aws_secret_access_key: s}
`))
	if err != nil {
		t.Fatal(err)
	}
	gs, err := factory.Guardrails(cfg, factory.GuardrailTypes())
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 1 || gs[0].Base().Name != "b" || gs[0].Base().Provider != "bedrock" {
		t.Errorf("guardrails: %+v", gs)
	}

	cfg.Guardrails[0].LiteLLMParams.Guardrail = "nope"
	if _, err := factory.Guardrails(cfg, factory.GuardrailTypes()); err == nil {
		t.Error("unknown guardrail type accepted")
	}
}

func TestCallbacks(t *testing.T) {
	cfg, err := config.Parse([]byte(`
litellm_settings:
  callbacks: [rec]
  success_callback: [rec]
  failure_callback: [other]
  callback_settings:
    rec: {endpoint: x}
`))
	if err != nil {
		t.Fatal(err)
	}
	reg := factory.CallbackTypes()
	var built []*recorder
	reg.Register(func(s callback.Settings) (any, error) {
		r := &recorder{settings: s}
		built = append(built, r)
		return r, nil
	}, "rec", "other")
	m, err := factory.Callbacks(cfg, reg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Callbacks()) != 2 || len(built) != 2 || built[0].settings["endpoint"] != "x" {
		t.Errorf("callbacks: %d built %d", len(m.Callbacks()), len(built))
	}
	cfg.LiteLLMSettings.Callbacks = append(cfg.LiteLLMSettings.Callbacks, "missing")
	if _, err := factory.Callbacks(cfg, reg, slog.Default()); err == nil {
		t.Error("unknown callback accepted")
	}
}
