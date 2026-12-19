package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
)

func newCostWorkerCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "cost-worker",
		Short: "Write the spends of general_settings.cost_queue to the database, serving only the health probes",
		Long: "Write the spends the proxies publish to general_settings.cost_queue to the database. " +
			"Run it when the proxies do not consume the queue (cost_queue.consume: false), or beside them; " +
			"a spend is counted once however many processes consume the queue.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			logger, err := o.logger(cmd)
			if err != nil {
				return err
			}
			cfg, err := o.loadConfig(logger)
			if err != nil {
				return err
			}
			h, cleanup, err := costWorker(cmd.Context(), cfg, logger)
			if err != nil {
				return err
			}
			return o.serve(cmd.Context(), logger, h, cleanup)
		},
	}
	o.addFlags(cmd)
	return cmd
}

// costWorker starts writing the spends of cfg's queue to its database, and returns the health
// probes and what stops it.
func costWorker(ctx context.Context, cfg *config.Config, logger *slog.Logger) (http.Handler, func(context.Context) error, error) {
	q := cfg.GeneralSettings.CostQueue
	if q == nil {
		return nil, nil, errors.New("cost-worker: general_settings.cost_queue is not set")
	}
	if cfg.DatabaseURL() == "" {
		return nil, nil, errors.New("cost-worker: general_settings.cost_queue needs a database_url")
	}
	if q.Type == config.CostQueueSNS && q.QueueURL == "" {
		// a proxy that only publishes needs none, but the worker reads the topic's SQS queue
		return nil, nil, errors.New("cost-worker: general_settings.cost_queue of type sns needs queue_url (the SQS queue subscribed to the topic) to be read")
	}
	store, err := keystore.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return nil, nil, err
	}
	queue, err := factory.SpendQueue(ctx, q, logger)
	if err != nil {
		return nil, nil, errors.Join(err, store.Close())
	}
	stop, failed := consume(queue, store, pricer(cfg), logger)
	logger.Info("writing the spend queue's batches to the database", "type", q.Type)
	mux := http.NewServeMux()
	// a worker whose consumption stopped writes nothing: its probes fail, to restart it
	handler.HealthOf(mux, failed)
	return mux, func(ctx context.Context) error {
		return errors.Join(stop(ctx), queue.Close(), store.Close())
	}, nil
}
