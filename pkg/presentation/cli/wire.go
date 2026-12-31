package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/otel"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/slowkey"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/costadmin"
)

// app is what every server builds from the config.
type app struct {
	guardrails []guardrail.Guardrail
	callbacks  *callback.Manager
	auth       *auth.Authenticator
	// keys is the store of the virtual keys, nil without a database.
	keys *keystore.Store
	// spend counts the calls' cost against the scopes their headers name: in the database, else in
	// the process
	spend *spend.Tracker
	// queue carries the spends to the database (general_settings.cost_queue), nil for none
	queue spend.Queue
	// stopConsuming ends the writing of the queue's spends, if this process writes them
	stopConsuming func(context.Context) error
	// blocked stores the texts guardrails refuse, nil without a database
	blocked *blockedtext.Writer
	// stopExpiring ends the deletion of those past their retention period
	stopExpiring func()
	mux          *http.ServeMux
}

// newApp builds the guardrails, callbacks, key store and auth of cfg, and a mux serving
// apply_guardrail and the health probes.
func newApp(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*app, error) {
	gs, err := factory.Guardrails(cfg, factory.GuardrailTypes())
	if err != nil {
		return nil, err
	}
	secret, _ := cfg.SealingKey()
	callbacks, err := factory.Callbacks(cfg, factory.CallbackTypes(otel.Console{Seal: logseal.New(secret).Seal, KnownModel: cfg.KnowsModel}), logger)
	if err != nil {
		return nil, err
	}
	if err := setIDKey(cfg.IDSecret()); err != nil {
		return nil, errors.Join(err, callbacks.Close(ctx))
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
	var authOpts []auth.Option
	if cfg.AllowsAnyone() {
		authOpts = append(authOpts, auth.AllowAnyone())
	}
	a.auth = auth.New(cfg.MasterKeys(), keys, authOpts...)
	var spends spend.Repository = spend.NewMemory()
	if a.keys != nil {
		spends = a.keys
	} else {
		logger.Info("no database: cost limits and spends are kept in this process (lost on restart)")
	}
	// the tracker prices the calls as the proxy does: at the same discounts and margins
	p := pricer(cfg)
	trackerOpts := []spend.TrackerOption{spend.WithLogger(logger), spend.WithPricer(p)}
	if q := cfg.GeneralSettings.CostQueue; q != nil {
		if a.keys == nil {
			return nil, errors.Join(errors.New("general_settings.cost_queue needs a database_url"), callbacks.Close(ctx))
		}
		if a.queue, err = factory.SpendQueue(ctx, q, logger); err != nil {
			return nil, errors.Join(err, callbacks.Close(ctx), a.keys.Close())
		}
		trackerOpts = append(trackerOpts, spend.WithQueue(a.queue))
		if q.Consumes() {
			a.stopConsuming, _ = consume(a.queue, a.keys, p, logger)
		}
		logger.Info("spends go through a queue", "type", q.Type, "consumed here", q.Consumes())
	}
	a.spend = spend.NewTracker(spends, trackerOpts...)
	if a.keys != nil {
		retention, err := cfg.BlockedTextsRetention()
		if err != nil {
			return nil, errors.Join(err, a.close(ctx))
		}
		sealer, err := blockedtext.NewSealer(func(salt []byte) (blockedtext.Keys, error) { return slowkey.New(secret, string(salt)) })
		if err != nil {
			return nil, errors.Join(err, a.close(ctx))
		}
		a.blocked = blockedtext.NewWriter(a.keys, sealer, retention, logger)
		a.stopExpiring = expire(a.keys, retention.Every, logger)
	}
	handler.NewCosts(a.auth, costadmin.New(spends, a.spend)).Register(a.mux)
	handler.NewApplyGuardrail(a.auth, applyguardrail.New(gs, callbacks, p.Map, applyguardrail.WithSpend(a.spend, cfg.SpendHeaders()),
		applyguardrail.WithBlockedTexts(a.blocked))).Register(a.mux)
	handler.Health(a.mux)
	return a, nil
}

// setIDKey derives the key of the ids that logs have in place of a client's from secret. Without one it stays that of
// this process.
func setIDKey(secret string) error {
	if secret == "" {
		return nil
	}
	root, err := slowkey.New(secret, callback.IDPurpose)
	if err != nil {
		return err
	}
	key, err := root.Derive(nil, callback.IDPurpose+"/hmac-sha256", 32)
	if err != nil {
		return err
	}
	callback.SetIDKey(key)
	return nil
}

// close flushes and closes the callbacks, writes the spends and the blocked texts not written yet, and
// closes the key store.
func (a *app) close(ctx context.Context) error {
	err := a.callbacks.Close(ctx)
	// the last spends are published (or written) before the queue's consumption stops: what it has
	// not written yet stays in the queue, for the next process that consumes it
	err = errors.Join(err, a.spend.Close(ctx))
	if a.stopConsuming != nil {
		err = errors.Join(err, a.stopConsuming(ctx))
	}
	if a.queue != nil {
		err = errors.Join(err, a.queue.Close())
	}
	err = errors.Join(err, a.storeBlocked(ctx))
	if a.stopExpiring != nil {
		a.stopExpiring()
	}
	if a.keys != nil {
		err = errors.Join(err, a.keys.Close())
	}
	return err
}

// expire deletes the expired blocked texts of repo in the background, now and at each interval every, until stop is called,
// which gives up the deletion under way.
func expire(repo blockedtext.Expirer, every time.Duration, logger *slog.Logger) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	safego.Go(func() {
		defer close(done)
		blockedtext.Expire(ctx, repo, every, logger)
	})
	return func() {
		cancel()
		<-done
	}
}

// blockedGrace is the least time that the blocked texts have at the end, whatever the callbacks and the queues took.
var blockedGrace = 10 * time.Second

// storeBlocked stores the blocked texts that wait, within ctx, or blockedGrace when that leaves less.
func (a *app) storeBlocked(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < blockedGrace {
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), blockedGrace)
		defer cancel()
		ctx = own
	}
	return a.blocked.Close(ctx)
}

// consume writes the spends of q to repo, its calls priced by p, until stop is called, which
// returns once the consumption has stopped (or its context is done). failed is the failure that
// stopped the consumption on its own, nil while it runs.
func consume(q spend.Queue, repo spend.Repository, p cost.Pricer, logger *slog.Logger) (stop func(context.Context) error, failed func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var failure atomic.Pointer[error]
	safego.Go(func() {
		defer close(done)
		err := spend.Consume(ctx, q, repo, p, logger)
		if err == nil && ctx.Err() == nil {
			err = errors.New("the consumption ended")
		}
		if err != nil {
			failure.Store(&err)
			logger.Error("the spend queue's consumption stopped: spends are not written to the database", "error", err)
		}
	})
	failed = func() error {
		if err := failure.Load(); err != nil {
			return fmt.Errorf("the spend queue's consumption stopped: %w", *err)
		}
		return nil
	}
	stop = func(ctx context.Context) error {
		cancel()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return stop, failed
}

// pricer prices calls as cfg says: at the prices of its cost map (general_settings.cost_map over the
// bundled one), with litellm_settings'
// discounts and margins.
func pricer(cfg *config.Config) cost.Pricer {
	return cost.Pricer{Map: cfg.CostMap(), Adjustments: cfg.CostAdjustments()}
}
