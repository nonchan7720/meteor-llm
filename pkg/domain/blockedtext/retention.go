package blockedtext

import (
	"context"
	"log/slog"
	"time"
)

// Retention is how long the texts are kept.
type Retention struct {
	// Until is when the texts of a call at the time expire: zero for never, as without it. Each row says its own, for
	// a process with another retention that deletes from the same database.
	Until func(at time.Time) time.Time
	// Every is how often those that expired are deleted.
	Every time.Duration
}

// Expirer deletes the rows that expired.
type Expirer interface {
	// DeleteBlockedTexts deletes at most limit rows that expired before the time, the first of them first, and returns
	// how many it found. It may run in several processes at once.
	DeleteBlockedTexts(ctx context.Context, before time.Time, limit int) (int, error)
}

// How many rows are deleted at once, so that no delete locks many for long, how long one takes at most, and
// when a deletion that failed is tried again, at the latest.
const (
	deleteBatch   = 1000
	deleteTimeout = time.Minute
	deleteRetry   = 10 * time.Minute
)

// Expire deletes from repo what expired: now, and then at each interval every, until ctx ends. Each process
// with the database may do so: a row another one deleted is none to delete.
func Expire(ctx context.Context, repo Expirer, every time.Duration, logger *slog.Logger) {
	for {
		wait := every
		n, err := expire(ctx, repo, time.Now())
		if ctx.Err() != nil {
			return
		}
		if n > 0 {
			logger.Info("deleted the blocked texts past their retention period", "deleted", n)
		}
		if err != nil {
			wait = min(wait, deleteRetry)
			logger.Error("the blocked texts past their retention period are not all deleted", "error", err, "retry_in", wait.String())
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

func expire(ctx context.Context, repo Expirer, before time.Time) (deleted int, err error) {
	for {
		batch, cancel := context.WithTimeout(ctx, deleteTimeout)
		n, err := repo.DeleteBlockedTexts(batch, before, deleteBatch)
		cancel()
		deleted += n
		if err != nil || n < deleteBatch {
			return deleted, err
		}
	}
}
