// Package setup builds the guardrails and callbacks a config names.
package factory

import (
	"fmt"
	"log/slog"

	"github.com/nonchan7720/meteor-llm/pkg/shared/registry"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/guardrail/bedrock"
)

// GuardrailRegistry maps the `guardrail` value of a config entry (e.g. "bedrock") to its factory
// (LiteLLM's guardrail_initializer_registry).
type GuardrailRegistry = registry.Registry[guardrail.Factory]

// CallbackRegistry maps callback names ("generic_api", "otel", ...) to their factories (LiteLLM's
// CustomLoggerRegistry).
type CallbackRegistry = registry.Registry[callback.Factory]

// GuardrailTypes returns the guardrail types this build supports.
func GuardrailTypes() *GuardrailRegistry {
	r := registry.New[guardrail.Factory]("guardrail")
	r.Register(bedrock.New, bedrock.Provider)
	return r
}

// Guardrails builds the guardrails of cfg, in config order.
func Guardrails(cfg *config.Config, reg *GuardrailRegistry) ([]guardrail.Guardrail, error) {
	out := make([]guardrail.Guardrail, 0, len(cfg.Guardrails))
	for _, e := range cfg.Guardrails {
		newGuardrail, err := reg.Lookup(e.LiteLLMParams.Guardrail)
		if err != nil {
			return nil, fmt.Errorf("guardrail %s: %w", e.GuardrailName, err)
		}
		g, err := newGuardrail(e.Base(), guardrail.Params(e.LiteLLMParams.Params))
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
		newCallback, err := reg.Lookup(n)
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		cb, err := newCallback(callback.Settings(s.CallbackSettings[n]))
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		m.Add(cb, events[n])
	}
	return m, nil
}

// CallbackTypes returns the callbacks this build supports.
func CallbackTypes() *CallbackRegistry {
	return registry.New[callback.Factory]("callback")
}
