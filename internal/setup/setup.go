// Package setup builds the guardrails and callbacks a config names.
package setup

import (
	"fmt"
	"log/slog"

	"github.com/nonchan7720/meteor-llm/internal/config"
	"github.com/nonchan7720/meteor-llm/pkg/callback"
	"github.com/nonchan7720/meteor-llm/pkg/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/guardrail/bedrock"
)

// GuardrailRegistry returns the guardrail types this build supports.
func GuardrailRegistry() *guardrail.Registry {
	r := guardrail.NewRegistry()
	r.Register(bedrock.Provider, bedrock.New)
	return r
}

// Guardrails builds the guardrails of cfg, in config order.
func Guardrails(cfg *config.Config, reg *guardrail.Registry) ([]guardrail.Guardrail, error) {
	out := make([]guardrail.Guardrail, 0, len(cfg.Guardrails))
	for _, e := range cfg.Guardrails {
		g, err := reg.New(e.LiteLLMParams.Guardrail, e.Base(), guardrail.Params(e.LiteLLMParams.Params))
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
func Callbacks(cfg *config.Config, reg *callback.Registry, logger *slog.Logger) (*callback.Manager, error) {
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
		cb, err := reg.New(n, callback.Settings(s.CallbackSettings[n]))
		if err != nil {
			return nil, fmt.Errorf("callback %s: %w", n, err)
		}
		m.Add(cb, events[n])
	}
	return m, nil
}

// CallbackRegistry returns the callbacks this build supports.
func CallbackRegistry() *callback.Registry {
	return callback.NewRegistry()
}
