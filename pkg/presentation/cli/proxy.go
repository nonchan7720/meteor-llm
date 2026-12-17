package cli

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/tokenizer"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

func newProxyCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "Serve the LLM proxy: the OpenAI Responses API and the Anthropic Messages API, with guardrails and callbacks",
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
			h, cleanup, err := proxyHandler(cmd.Context(), cfg, logger, http.DefaultTransport)
			if err != nil {
				return err
			}
			return o.serve(cmd.Context(), logger, h, cleanup)
		},
	}
	o.addFlags(cmd)
	return cmd
}

// proxyHandler builds the proxy of cfg; transport reaches the providers.
func proxyHandler(ctx context.Context, cfg *config.Config, logger *slog.Logger, transport http.RoundTripper) (http.Handler, func(context.Context) error, error) {
	deployments, err := cfg.Deployments()
	if err != nil {
		return nil, nil, err
	}
	settings, err := cfg.Router()
	if err != nil {
		return nil, nil, err
	}
	routes, err := router.New(deployments, settings)
	if err != nil {
		return nil, nil, err
	}
	a, err := newApp(ctx, cfg, logger)
	if err != nil {
		return nil, nil, err
	}
	// no client timeout: streams last as long as the model writes; deployments set their own
	gateway := upstream.New(&http.Client{Transport: transport})
	handler.NewLLMProxy(a.auth, proxy.New(llm.NewDeployments(deployments), gateway, a.guardrails, a.callbacks, proxy.WithRouter(routes),
		proxy.WithTokenCounter(tokens.NewCounter(tokenizer.Cl100k)))).Register(a.mux)
	var keys *keyadmin.Service
	if a.keys != nil {
		keys = keyadmin.New(a.keys)
		keys.MasterKeys = cfg.MasterKeys()
	}
	handler.NewKeys(a.auth, keys).Register(a.mux)
	return a.mux, a.close, nil
}
