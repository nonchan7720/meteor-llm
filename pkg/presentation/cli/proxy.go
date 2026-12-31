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
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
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
	stopExpiry := func() {}
	if a.keys != nil {
		stopExpiry = expireItems(a.keys, logger)
	}
	cleanup := func(ctx context.Context) error {
		stopExpiry()
		err := errors.Join(a.close(ctx), closeCache())
		if shared != nil {
			err = errors.Join(err, shared.Close())
		}
		return err
	}
	// no client timeout: streams last as long as the model writes; deployments set their own
	gateway := upstream.New(&http.Client{Transport: transport})
	responseIDs, warning := cfg.ResponseIDs()
	if warning != "" {
		logger.Warn(warning)
	}
	if a.keys != nil {
		responseIDs.Items = a.keys
	}
	servers, serverTimeout := cfg.ModelInfoServers()
	modelInfo := proxy.WithModelInfoServers(upstream.NewModelInfoClient(transport, serverTimeout), servers)
	llmProxy := handler.NewLLMProxy(a.auth, proxy.New(llm.NewDeployments(deployments), gateway, a.guardrails, a.callbacks, proxy.WithRouter(routes),
		proxy.WithTokenCounter(tokens.NewCounter(tokenizer.Cl100k)), proxy.WithSpend(a.spend, cfg.SpendHeaders()),
		proxy.WithCostAdjustments(cfg.CostAdjustments()), proxy.WithCostMap(cfg.CostMap()), modelInfo, cacheOpt,
		proxy.WithResponseIDSecurity(responseid.New(responseIDs)), proxy.WithVectorStores(cfg.VectorStores())))
	llmProxy.ModelsCreated = config.ModelCreatedAt()
	llmProxy.Register(a.mux)
	var keys *keyadmin.Service
	if a.keys != nil {
		keys = keyadmin.New(a.keys)
		keys.MasterKeys = cfg.MasterKeys()
	}
	handler.NewKeys(a.auth, keys).Register(a.mux)
	return a.mux, cleanup, nil
}

// itemExpiry is how often the items of responses that can no longer be referenced are deleted. Every replica
// deletes them, whichever recorded them.
const itemExpiry = time.Hour

// expireItems deletes them, from now on until stop is called.
func expireItems(store *keystore.Store, logger *slog.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(itemExpiry)
		defer tick.Stop()
		for {
			if _, err := store.DeleteItems(ctx, time.Now().Add(-responseid.ItemRetention)); err != nil && ctx.Err() == nil {
				logger.Error("deleting the expired items of responses", "err", err)
			}
			select {
			case <-tick.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() { cancel(); <-done }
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
