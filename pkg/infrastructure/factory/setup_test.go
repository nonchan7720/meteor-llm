package factory_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/responsecache"
)

type recorder struct {
	settings callback.Settings
}

func (r *recorder) LogSuccessEvent(context.Context, *callback.LogEvent) error { return nil }
func (r *recorder) LogFailureEvent(context.Context, *callback.LogEvent) error { return nil }

func TestGuardrails(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`
guardrails:
  - guardrail_name: b
    litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: id, guardrailVersion: "1", aws_region_name: us-east-1, aws_access_key_id: a, aws_secret_access_key: s}
`))
	if err != nil {
		t.Fatal(err)
	}
	gs, err := factory.Guardrails(cfg, factory.GuardrailTypes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 1 || gs[0].Base().Name != "b" || gs[0].Base().Provider != "bedrock" {
		t.Errorf("guardrails: %+v", gs)
	}

	// one that masks the request checks all of it each time
	params := &cfg.Guardrails[0].LiteLLMParams
	params.OnlyNewMessages = true
	for _, masks := range []config.Flag{false, true} {
		params.MaskRequestContent = masks
		gs, err := factory.Guardrails(cfg, factory.GuardrailTypes(), nil)
		if err != nil || (gs[0].Base().Scanned == nil) != bool(masks) {
			t.Errorf("mask_request_content %v: %v, %+v", masks, err, gs[0].Base())
		}
	}

	cfg.Guardrails[0].LiteLLMParams.Guardrail = "nope"
	if _, err := factory.Guardrails(cfg, factory.GuardrailTypes(), nil); err == nil {
		t.Error("unknown guardrail type accepted")
	}
}

// The texts that a guardrail let through are checked again once it is set otherwise, but not for new credentials.
func TestScannedTextsAreOfTheSettings(t *testing.T) {
	t.Parallel()
	store := responsecache.NewMemory(time.Hour)
	build := func(version, options, secret string) *guardrail.Base {
		t.Helper()
		cfg, err := config.Parse([]byte(`
guardrails:
  - guardrail_name: b
    litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: id, guardrailVersion: "` + version + `", aws_region_name: us-east-1,
      aws_access_key_id: a, aws_secret_access_key: ` + secret + `, only_scan_new_messages: true` + options + `}
`))
		if err != nil {
			t.Fatal(err)
		}
		gs, err := factory.Guardrails(cfg, factory.GuardrailTypes(), store)
		if err != nil {
			t.Fatal(err)
		}
		return gs[0].Base()
	}
	req := &hook.Request{Headers: http.Header{"X-Litellm-Session-Id": {"s"}}}
	build("1", "", "s").Scanned.Passed(t.Context(), req, guardrail.PreCall, []string{"one"})
	for name, c := range map[string]struct {
		base *guardrail.Base
		left int
	}{
		"as it was":       {build("1", "", "s"), 0},
		"new credentials": {build("1", "", "s2"), 0},
		"another version": {build("2", "", "s"), 1},
		"another scope":   {build("1", ", skip_system_message_in_guardrail: true", "s"), 1},
		"a new option":    {build("1", ", keywords: [a], detect_secrets: true", "s"), 1},
		"another output":  {build("1", ", outputScope: FULL", "s"), 1},
	} {
		if left, known := c.base.Scanned.New(t.Context(), req, guardrail.PreCall, []string{"one"}); !known || len(left) != c.left {
			t.Errorf("%s: %v left, %v", name, left, known)
		}
	}
}

func TestCallbacks(t *testing.T) {
	t.Parallel()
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
	reg.Register(func(s callback.Settings, _ *slog.Logger) (any, error) {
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

func TestCallbackSettings(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`
litellm_settings:
  callbacks: [s3_v2, generic_api, my_hook]
  s3_callback_params: {s3_bucket_name: logs}
  generic_logger_headers: {x-team: a}
callback_settings:
  generic_api: {endpoint: ignored}
  my_hook: {callback_type: generic_api, endpoint: "https://hooks.example.com", headers: {x-k: v}}
`))
	if err != nil {
		t.Fatal(err)
	}
	reg := factory.CallbackTypes()
	got := map[string][]callback.Settings{}
	rec := func(name string) callback.Factory {
		return func(s callback.Settings, _ *slog.Logger) (any, error) {
			got[name] = append(got[name], s)
			return &recorder{settings: s}, nil
		}
	}
	reg.Register(rec("s3"), "s3", "s3_v2")
	reg.Register(rec("generic_api"), "generic_api")
	if _, err := factory.Callbacks(cfg, reg, slog.Default()); err != nil {
		t.Fatal(err)
	}
	if len(got["s3"]) != 1 || got["s3"][0]["s3_bucket_name"] != "logs" {
		t.Errorf("s3 settings: %v", got["s3"])
	}
	// the plain generic_api takes its endpoint from the environment, as in LiteLLM; a named one
	// (callback_type: generic_api) is built with the same factory and its own settings
	g := got["generic_api"]
	if len(g) != 2 {
		t.Fatalf("generic_api built %d times", len(g))
	}
	if _, ok := g[0]["endpoint"]; ok {
		t.Errorf("plain generic_api took callback_settings: %v", g[0])
	}
	if g[1]["endpoint"] != "https://hooks.example.com" {
		t.Errorf("named generic_api settings: %v", g[1])
	}
	for _, s := range g {
		if h, _ := s["generic_logger_headers"].(map[string]string); h["x-team"] != "a" {
			t.Errorf("generic_logger_headers: %v", s)
		}
	}

	cfg.CallbackSettings["my_hook"] = map[string]any{"callback_type": "generic_api"}
	if _, err := factory.Callbacks(cfg, reg, slog.Default()); err == nil {
		t.Error("a named generic_api callback without an endpoint was accepted")
	}
}

func TestBuiltinCallbacks(t *testing.T) {
	t.Setenv("OTEL_EXPORTER", "console")
	cfg, err := config.Parse([]byte(`
litellm_settings:
  callbacks: [otel, my_hook]
callback_settings:
  my_hook: {callback_type: generic_api, endpoint: "http://127.0.0.1:9", headers: {}}
`))
	if err != nil {
		t.Fatal(err)
	}
	m, err := factory.Callbacks(cfg, factory.CallbackTypes(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Callbacks()) != 2 {
		t.Errorf("callbacks: %d", len(m.Callbacks()))
	}
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
