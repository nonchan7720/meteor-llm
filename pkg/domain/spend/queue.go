package spend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Batch is the spend of a flush: the amounts a process queued for each scope since its last one.
// Its ID makes it count once, however often a queue delivers it.
type Batch struct {
	ID string `json:"id"`
	// At is when the amounts were spent (the flush): a spend past its reset then starts over.
	At      time.Time `json:"at"`
	Amounts []Amount  `json:"spends"`
}

// Amount is what a scope spent.
type Amount struct {
	Key    string  `json:"key"`
	Value  string  `json:"value"`
	Amount float64 `json:"amount"`
}

// Scope is the amount's scope.
func (a Amount) Scope() Scope { return Scope{Key: a.Key, Value: a.Value} }

// batchVersion is the version of the JSON a batch is sent as.
const batchVersion = 1

type batchJSON struct {
	Version int `json:"v"`
	Batch
}

// Encode is the batch as a queue's message carries it.
func (b Batch) Encode() ([]byte, error) {
	return json.Marshal(batchJSON{Version: batchVersion, Batch: b})
}

// DecodeBatch reads a batch a queue delivered.
func DecodeBatch(data []byte) (Batch, error) {
	var b batchJSON
	if err := json.Unmarshal(data, &b); err != nil {
		return Batch{}, fmt.Errorf("spend batch: %w", err)
	}
	if b.Version != batchVersion {
		return Batch{}, fmt.Errorf("spend batch: version %d, want %d", b.Version, batchVersion)
	}
	if b.ID == "" || b.At.IsZero() {
		return Batch{}, errors.New("spend batch: no id or time")
	}
	return b.Batch, nil
}

// Queue carries the batches of the processes that publish them to those that consume them, which
// write them to the Repository. Delivery is at least once: Repository.ApplyBatch counts a batch
// once.
type Queue interface {
	// Publish sends a batch. An error leaves it to be sent again (with the same ID).
	Publish(ctx context.Context, b Batch) error
	// Consume hands the batches to handle until ctx is done. A batch handle fails is delivered again
	// later; a message that is no batch is dropped (and logged).
	Consume(ctx context.Context, handle func(context.Context, Batch) error) error
	// Close releases the queue's connections.
	Close() error
}

// Consume writes the batches of q to repo until ctx is done: what a process that consumes the
// queue runs. A batch that fails to be written is delivered again by the queue.
func Consume(ctx context.Context, q Queue, repo Repository, logger *slog.Logger) error {
	err := q.Consume(ctx, func(ctx context.Context, b Batch) error {
		if err := repo.ApplyBatch(ctx, b); err != nil {
			logger.ErrorContext(ctx, "spend: writing a batch from the queue failed; it will be delivered again",
				"batch", b.ID, "error", err)
			return err
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// MaxDelivered is how long a batch's ID is kept to count it once: a queue that delivers a batch
// again later than this counts it again. 14 days is the most SQS keeps a message.
const MaxDelivered = 14 * 24 * time.Hour
