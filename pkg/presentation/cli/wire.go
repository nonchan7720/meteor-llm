package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

// app is what every server builds from the config.
type app struct {
	guardrails []guardrail.Guardrail
	callbacks  *callback.Manager
	auth       *auth.Authenticator
	// keys is the store of the virtual keys, nil without a database.
	keys *keystore.Store
	mux  *http.ServeMux
}

// newApp builds the guardrails, callbacks, key store and auth of cfg, and a mux serving
// apply_guardrail and the health probes.
func newApp(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*app, error) {
	gs, err := factory.Guardrails(cfg, factory.GuardrailTypes())
	if err != nil {
		return nil, err
	}
	callbacks, err := factory.Callbacks(cfg, factory.CallbackTypes(), logger)
	if err != nil {
		return nil, err
	}
	a := &app{guardrails: gs, callbacks: callbacks, mux: http.NewServeMux()}
	var keys apikey.Repository
	if url := cfg.DatabaseURL(); url != "" {
		if a.keys, err = keystore.Open(ctx, url); err != nil {
			_ = callbacks.Close(ctx)
			return nil, err
		}
		keys = a.keys
	}
	a.auth = auth.New(cfg.MasterKeys(), keys)
	handler.NewApplyGuardrail(a.auth, applyguardrail.New(gs, callbacks)).Register(a.mux)
	handler.Health(a.mux)
	return a, nil
}

// close flushes and closes the callbacks, and closes the key store.
func (a *app) close(ctx context.Context) error {
	err := a.callbacks.Close(ctx)
	if a.keys != nil {
		err = errors.Join(err, a.keys.Close())
	}
	return err
}
