package cli

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/internal/auth"
	"github.com/nonchan7720/meteor-llm/internal/config"
	"github.com/nonchan7720/meteor-llm/internal/guardrailserver"
	"github.com/nonchan7720/meteor-llm/internal/setup"
)

func newGuardrailCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "guardrail",
		Short: "Guardrails on their own",
	}
	cmd.AddCommand(newGuardrailServeCommand())
	return cmd
}

func newGuardrailServeCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the configured guardrails at POST /guardrails/apply_guardrail, without proxying models",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			logger, err := o.logger(cmd)
			if err != nil {
				return err
			}
			cfg, err := o.loadConfig(logger)
			if err != nil {
				return err
			}
			h, cleanup, err := guardrailHandler(cfg, logger)
			if err != nil {
				return err
			}
			return o.serve(cmd.Context(), logger, h, cleanup)
		},
	}
	o.addFlags(cmd)
	return cmd
}

// guardrailHandler builds the guardrail server of cfg.
func guardrailHandler(cfg *config.Config, logger *slog.Logger) (http.Handler, func(context.Context) error, error) {
	gs, err := setup.Guardrails(cfg, setup.GuardrailRegistry())
	if err != nil {
		return nil, nil, err
	}
	callbacks, err := setup.Callbacks(cfg, setup.CallbackRegistry(), logger)
	if err != nil {
		return nil, nil, err
	}
	s := guardrailserver.New(gs, auth.New(cfg.MasterKeys()), callbacks, logger)
	return s.Handler(), callbacks.Close, nil
}
