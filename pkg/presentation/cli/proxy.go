package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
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
	shared, err := sharedState(ctx, cfg, logger)
	if err != nil {
		return nil, nil, err
	}
	var routerOpts []router.Option
	if shared != nil {
		routerOpts = append(routerOpts, router.WithState(router.NewSharedState(shared)))
	}
	routes, err := router.New(deployments, settings, routerOpts...)
	if err != nil {
		return nil, nil, closeAlso(err, shared)
	}
	a, err := newApp(ctx, cfg, logger)
	if err != nil {
		return nil, nil, closeAlso(err, shared)
	}
	cleanup := a.close
	if shared != nil {
		cleanup = func(ctx context.Context) error { return errors.Join(a.close(ctx), shared.Close()) }
	}
	// no client timeout: streams last as long as the model writes; deployments set their own
	gateway := upstream.New(&http.Client{Transport: transport})
	handler.NewLLMProxy(a.auth, proxy.New(llm.NewDeployments(deployments), gateway, a.guardrails, a.callbacks, proxy.WithRouter(routes),
		proxy.WithTokenCounter(tokens.NewCounter(tokenizer.Cl100k)), proxy.WithSpend(a.spend, cfg.SpendHeaders()),
		proxy.WithCostAdjustments(cfg.CostAdjustments()), proxy.WithCostMap(cfg.CostMap()))).Register(a.mux)
	var keys *keyadmin.Service
	if a.keys != nil {
		keys = keyadmin.New(a.keys)
		keys.MasterKeys = cfg.MasterKeys()
	}
	handler.NewKeys(a.auth, keys).Register(a.mux)
	return a.mux, cleanup, nil
}

// inferredRedisPing is how long a Redis only the REDIS_* variables name has to answer at start.
const inferredRedisPing = 2 * time.Second

// sharedState is the Redis the router shares its state through, or nil to keep it in the process.
func sharedState(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*redisstore.Store, error) {
	rc, err := cfg.Redis(os.LookupEnv)
	if err != nil || rc == nil {
		return nil, err
	}
	for _, w := range rc.Warnings {
		logger.Warn(w)
	}
	// LiteLLM never fails to start for a Redis only the environment names: it stays in memory
	inMemory := func(err error) (*redisstore.Store, error) {
		logger.Warn("the REDIS_* variables name a Redis this proxy cannot use: the router keeps its state in this process", "err", err)
		return nil, nil
	}
	if rc.Unusable != nil {
		return inMemory(rc.Unusable)
	}
	store, err := redisstore.New(rc.Options, redisstore.WithLogger(logger))
	if err != nil {
		if rc.Inferred {
			return inMemory(err)
		}
		return nil, err
	}
	if rc.Inferred {
		ping, cancel := context.WithTimeout(ctx, inferredRedisPing)
		defer cancel()
		if err := store.Ping(ping); err != nil {
			if cerr := store.Close(); cerr != nil {
				logger.Warn("closing the Redis connections", "err", cerr)
			}
			return inMemory(err)
		}
	}
	logger.Info("the router shares its state through Redis")
	return store, nil
}

// closeAlso closes the store, if any, after err.
func closeAlso(err error, store *redisstore.Store) error {
	if store == nil {
		return err
	}
	return errors.Join(err, store.Close())
}
