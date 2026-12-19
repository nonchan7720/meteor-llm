// Package spendqueue carries the cost of calls (spend.Batch) between the proxies that publish it and
// the consumers that write it to the database, through a message queue (each of this package's files
// is one). Every queue delivers a batch at least once; the database counts it once
// (spend.Repository.ApplyBatch).
package spendqueue

import (
	"context"
	"log/slog"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// Default names of the queue's resources.
const (
	DefaultName  = "meteor-llm-cost-spends"
	DefaultGroup = "meteor-llm"
)

// retryWait is how long a consumer waits after its queue failed before it reads again.
const retryWait = time.Second

// sleep waits d, or until ctx is done (false then).
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// deliver hands a message's batch to handle: true when the message is done with (handled, or no
// batch, which is dropped and logged), false when it is to be delivered again.
func deliver(ctx context.Context, logger *slog.Logger, data []byte, handle func(context.Context, spend.Batch) error) bool {
	b, err := spend.DecodeBatch(data)
	if err != nil {
		logger.ErrorContext(ctx, "spend queue: dropping a message that is no spend batch", "error", err)
		return true
	}
	return handle(ctx, b) == nil
}
