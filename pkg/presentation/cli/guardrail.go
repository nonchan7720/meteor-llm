package cli

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	cachestore "github.com/nonchan7720/meteor-llm/pkg/infrastructure/responsecache"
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
			h, cleanup, err := guardrailHandler(cmd.Context(), cfg, logger)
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
func guardrailHandler(ctx context.Context, cfg *config.Config, logger *slog.Logger) (http.Handler, func(context.Context) error, error) {
	a, err := newApp(ctx, cfg, cachestore.NewMemory(guardrail.ScannedTTL), logger)
	if err != nil {
		return nil, nil, err
	}
	return a.mux, a.close, nil
}
