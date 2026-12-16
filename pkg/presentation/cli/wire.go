package cli

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

// app is what every server builds from the config.
type app struct {
	guardrails []guardrail.Guardrail
	callbacks  *callback.Manager
	auth       *auth.Authenticator
	mux        *http.ServeMux
}

// newApp builds the guardrails, callbacks and auth of cfg, and a mux serving apply_guardrail and the
// health probes.
func newApp(cfg *config.Config, logger *slog.Logger) (*app, error) {
	gs, err := factory.Guardrails(cfg, factory.GuardrailTypes())
	if err != nil {
		return nil, err
	}
	callbacks, err := factory.Callbacks(cfg, factory.CallbackTypes(), logger)
	if err != nil {
		return nil, err
	}
	a := &app{guardrails: gs, callbacks: callbacks, auth: auth.New(cfg.MasterKeys()), mux: http.NewServeMux()}
	handler.NewApplyGuardrail(a.auth, applyguardrail.New(gs, callbacks)).Register(a.mux)
	handler.Health(a.mux)
	return a, nil
}

// close flushes and closes the callbacks.
func (a *app) close(ctx context.Context) error {
	return a.callbacks.Close(ctx)
}
