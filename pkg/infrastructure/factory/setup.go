// Package factory builds the guardrails, callbacks and spend queue a config names.
package factory

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/shared/registry"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/datadog"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/genericapi"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/otel"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/s3"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/guardrail/bedrock"
)

// GuardrailRegistry maps the `guardrail` value of a config entry (e.g. "bedrock") to its factory
// (LiteLLM's guardrail_initializer_registry).
type GuardrailRegistry = registry.Registry[guardrail.Factory]

// CallbackRegistry maps callback names ("generic_api", "otel", ...) to their factories (LiteLLM's
// CustomLoggerRegistry).
type CallbackRegistry = registry.Registry[callback.Factory]

// CallbackTypes returns the callbacks this build supports.
func CallbackTypes() *CallbackRegistry {
	r := registry.New[callback.Factory]("callback")
	r.Register(factoryOf(genericapi.New), genericapi.Name)
	r.Register(factoryOf(datadog.New), datadog.Name)
	r.Register(factoryOf(s3.New), s3.Names...)
	r.Register(factoryOf(otel.New), otel.Name)
	return r
}

// factoryOf adapts a constructor that returns its concrete type.
func factoryOf[T any](f func(callback.Settings, *slog.Logger) (T, error)) callback.Factory {
	return func(s callback.Settings, logger *slog.Logger) (any, error) {
		cb, err := f(s, logger)
		if err != nil {
			return nil, err
		}
		return cb, nil
	}
}

// GuardrailTypes returns the guardrail types this build supports.
func GuardrailTypes() *GuardrailRegistry {
	r := registry.New[guardrail.Factory]("guardrail")
	r.Register(bedrock.New, bedrock.Provider)
	return r
}

// Guardrails builds the guardrails of cfg, in config order. Those with only_scan_new_messages remember in
// scanned, for as long as the config says, what they let through.
func Guardrails(cfg *config.Config, reg *GuardrailRegistry, scanned guardrail.TextStore) ([]guardrail.Guardrail, error) {
	ttl := config.ScannedTextsTTL(os.LookupEnv)
	out := make([]guardrail.Guardrail, 0, len(cfg.Guardrails))
	for _, e := range cfg.Guardrails {
		newGuardrail, err := reg.Lookup(e.LiteLLMParams.Guardrail)
		if err != nil {
			return nil, fmt.Errorf("guardrail %s: %w", e.GuardrailName, err)
		}
		base, params := e.Base(cfg.LiteLLMSettings), guardrail.Params(e.LiteLLMParams.Params)
		// what is masked cannot be written back to a text that is left out, so one that masks checks them all
		if bool(e.LiteLLMParams.OnlyNewMessages) && !base.MaskRequestContent && !base.MaskResponseContent {
			settings, err := base.Fingerprint(params)
			if err != nil {
				return nil, fmt.Errorf("guardrail %s: %w", e.GuardrailName, err)
			}
			base.Scanned = guardrail.NewScannedTexts(scanned, ttl, base.Name+":"+settings)
		}
		g, err := newGuardrail(base, params)
		if err != nil {
			return nil, fmt.Errorf("guardrail %s: %w", e.GuardrailName, err)
		}
		out = append(out, g)
	}
	return out, nil
}

// Callbacks builds the callbacks of cfg: `callbacks` are logged on success and failure,
// `success_callback` on success and `failure_callback` on failure. A name in several lists is built
// once.
func Callbacks(cfg *config.Config, reg *CallbackRegistry, logger *slog.Logger) (*callback.Manager, error) {
	m := callback.NewManager(logger)
	s := cfg.LiteLLMSettings
	events := map[string]callback.Event{}
	var order []string
	add := func(names []string, ev callback.Event) {
		for _, n := range names {
			if _, ok := events[n]; !ok {
				order = append(order, n)
			}
			events[n] |= ev
		}
	}
	add(s.Callbacks, callback.EventBoth)
	add(s.SuccessCallback, callback.EventSuccess)
	add(s.FailureCallback, callback.EventFailure)
	for _, n := range order {
		typ, settings, err := callbackSettings(cfg, n)
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		newCallback, err := reg.Lookup(typ)
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		cb, err := newCallback(settings, logger)
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		m.Add(cb, events[n])
	}
	return m, nil
}

// callbackSettings resolves a callback name to its type and settings as LiteLLM does:
//   - an entry of callback_settings with `callback_type: generic_api` is a generic_api callback
//     under that name, with its own endpoint and headers;
//   - s3 / s3_v2 read litellm_settings.s3_callback_params;
//   - the plain generic_api is configured by the environment;
//   - any other callback reads callback_settings.<name>.
//
// Every generic_api callback also gets litellm_settings.generic_logger_headers.
func callbackSettings(cfg *config.Config, name string) (string, callback.Settings, error) {
	own := cfg.CallbackSettings[name]
	genericHeaders := func(s callback.Settings) callback.Settings {
		out := maps.Clone(s)
		if out == nil {
			out = callback.Settings{}
		}
		if h := cfg.LiteLLMSettings.GenericLoggerHeaders; h != nil {
			out[genericapi.GenericLoggerHeadersKey] = h
		}
		return out
	}
	if t, _ := own["callback_type"].(string); t == genericapi.Name && name != genericapi.Name {
		if e, _ := own["endpoint"].(string); e == "" {
			return "", nil, errors.New("callback_settings: a generic_api callback needs an endpoint")
		}
		return genericapi.Name, genericHeaders(own), nil
	}
	switch {
	case name == genericapi.Name:
		return name, genericHeaders(nil), nil
	case slices.Contains(s3.Names, name):
		return name, callback.Settings(cfg.LiteLLMSettings.S3CallbackParams), nil
	}
	return name, callback.Settings(own), nil
}
