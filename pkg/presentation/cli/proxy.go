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
	"github.com/nonchan7720/meteor-llm/pkg/domain/threads"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
	cachestore "github.com/nonchan7720/meteor-llm/pkg/infrastructure/responsecache"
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
	cacheOpt, closeCache, err := responseCache(cfg, logger)
	if err != nil {
		return nil, nil, closeAlso(errors.Join(err, a.close(ctx)), shared)
	}
	owners, ownersRedis, err := threadOwners(ctx, cfg, shared, logger)
	if err != nil {
		return nil, nil, closeAlso(errors.Join(err, a.close(ctx), closeCache()), shared)
	}
	cleanup := func(ctx context.Context) error {
		return closeAlso(closeAlso(errors.Join(a.close(ctx), closeCache()), shared), ownersRedis)
	}
	// no client timeout: streams last as long as the model writes; deployments set their own
	gateway := upstream.New(&http.Client{Transport: transport})
	handler.NewLLMProxy(a.auth, proxy.New(llm.NewDeployments(deployments), gateway, a.guardrails, a.callbacks, proxy.WithRouter(routes),
		proxy.WithTokenCounter(tokens.NewCounter(tokenizer.Cl100k)), proxy.WithSpend(a.spend, cfg.SpendHeaders()),
		proxy.WithCostAdjustments(cfg.CostAdjustments()), proxy.WithCostMap(cfg.CostMap()), proxy.WithThreadOwners(owners), cacheOpt)).Register(a.mux)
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
	if err != nil {
		return nil, err
	}
	return connect(ctx, rc, "the router's state", logger)
}

// threadOwners remembers whom the messages of message threads were made for, shared through the
// proxy's coordination Redis if it has one: routerState, unless the router has a Redis of its own. The
// store returned is the one to close besides it, if any.
func threadOwners(ctx context.Context, cfg *config.Config, routerState *redisstore.Store, logger *slog.Logger) (*threads.Owners, *redisstore.Store, error) {
	shared := routerState
	var own *redisstore.Store
	if cfg.RouterHasOwnRedis() {
		rc, err := cfg.CoordinationRedis(os.LookupEnv)
		if err != nil {
			return nil, nil, err
		}
		if own, err = connect(ctx, rc, "the owners of message threads", logger); err != nil {
			return nil, nil, err
		}
		shared = own
	}
	if shared == nil {
		return threads.NewOwners(), nil, nil
	}
	return threads.NewOwners(threads.WithShared(shared)), own, nil
}

// connect is the Redis rc names (nil for none), which the proxy shares what through, or nil to keep it
// in the process.
func connect(ctx context.Context, rc *config.Redis, what string, logger *slog.Logger) (*redisstore.Store, error) {
	if rc == nil {
		return nil, nil
	}
	for _, w := range rc.Warnings {
		logger.Warn(w)
	}
	// LiteLLM never fails to start for a Redis only the environment names: it stays in memory
	inMemory := func(err error) (*redisstore.Store, error) {
		logger.Warn("the REDIS_* variables name a Redis this proxy cannot use: it is kept in this process", "what", what, "err", err)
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
	if rc.Inferred && !rc.Unchecked {
		ping, cancel := context.WithTimeout(ctx, inferredRedisPing)
		defer cancel()
		if err := store.Ping(ping); err != nil {
			if cerr := store.Close(); cerr != nil {
				logger.Warn("closing the Redis connections", "err", cerr)
			}
			return inMemory(err)
		}
	}
	logger.Info("shared through Redis", "what", what)
	return store, nil
}

// closeAlso closes the store, if any, after err.
func closeAlso(err error, store *redisstore.Store) error {
	if store == nil {
		return err
	}
	return errors.Join(err, store.Close())
}

// responseCache is the proxy's response cache (litellm_settings.cache): an option that turns it
// on, or does nothing without one, and what closes its Redis.
func responseCache(cfg *config.Config, logger *slog.Logger) (proxy.Option, func() error, error) {
	none := func(*proxy.Proxy) {}
	noClose := func() error { return nil }
	rc, err := cfg.ResponseCache(os.LookupEnv)
	if err != nil || rc == nil {
		return none, noClose, err
	}
	share, err := cfg.CacheHitCostRatio()
	if err != nil {
		return none, noClose, err
	}
	for _, w := range rc.Warnings {
		logger.Warn(w)
	}
	if rc.Redis == nil {
		logger.Info("responses are cached in this process")
		return proxy.WithResponseCache(rc.Settings, cachestore.NewMemory(rc.DefaultTTL), share), noClose, nil
	}
	client, err := redisstore.New(*rc.Redis, redisstore.WithLogger(logger))
	if err != nil {
		return none, noClose, err
	}
	logger.Info("responses are cached in Redis")
	return proxy.WithResponseCache(rc.Settings, cachestore.NewRedis(client, rc.DefaultTTL), share), client.Close, nil
}
