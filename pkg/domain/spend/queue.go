package spend

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Batch is what a process publishes at a flush: the calls of one session (or of none) it recorded
// since its last flush, as they were. Who consumes it prices them (see Batch.Tally): the queue
// carries no cost. Its ID makes it count once, however often a queue delivers it.
type Batch struct {
	ID string `json:"id"`
	// At is when the batch was made: a spend past its reset then starts over.
	At time.Time `json:"at"`
	// Session is the session of the batch's calls (see SessionOf), empty for calls of none.
	Session string `json:"session,omitempty"`
	Calls   []Call `json:"calls"`
}

// NewBatch is a batch of the calls, all of the session.
func NewBatch(id string, at time.Time, session string, calls []Call) Batch {
	return Batch{ID: id, At: at.UTC(), Session: session, Calls: calls}
}

// Group is what a queue that orders or shares out its messages by group (an SQS FIFO or fair
// queue, an SNS topic, a Kafka partition) groups the batch by: its session, else its own ID.
func (b Batch) Group() string { return cmp.Or(b.Session, b.ID) }

// Tally is what the batch adds to the scopes' spends, its calls priced by p: what its consumer
// writes (see Repository.Apply).
func (b Batch) Tally(p cost.Pricer) Tally {
	sums := map[Scope]float64{}
	for _, c := range b.Calls {
		priced, ok := p.Price(c.Record)
		if !ok || priced.Cost <= 0 {
			continue
		}
		for _, s := range c.Scopes {
			sums[s] += priced.Cost
		}
	}
	t := Tally{ID: b.ID, At: b.At}
	for s, a := range sums {
		t.Amounts = append(t.Amounts, Amount{Key: s.Key, Value: s.Value, Amount: a})
	}
	slices.SortFunc(t.Amounts, func(x, y Amount) int {
		return cmp.Or(cmp.Compare(x.Key, y.Key), cmp.Compare(x.Value, y.Value))
	})
	return t
}

// Tally is what a batch adds to the scopes' spends. Its ID (the batch's) makes it count once.
type Tally struct {
	ID string
	// At is when the amounts were spent: a spend past its reset then starts over.
	At      time.Time
	Amounts []Amount
}

// Amount is what a scope spent.
type Amount struct {
	Key, Value string
	Amount     float64
}

// Scope is the amount's scope.
func (a Amount) Scope() Scope { return Scope{Key: a.Key, Value: a.Value} }

// batchVersion is the latest version of the JSON a batch is sent as. A batch is sent as the oldest
// version that holds what its calls carry, so that readers of that version still count it:
//
//   - 1: calls priced where they are read.
//   - 2: also calls carrying a price settled already (cost.Record.Settled), which a reader of
//     version 1 would not count: it refuses the batch, and logs it, instead of undercounting it.
//     The Tracker sends such calls in batches of their own, so a reader of version 1 drops none
//     of the others.
const batchVersion = 2

// version is the version the batch is sent as.
func (b Batch) version() int {
	for _, c := range b.Calls {
		if c.Record.Settled != nil {
			return 2
		}
	}
	return 1
}

type batchJSON struct {
	Version int `json:"v"`
	Batch
}

// Encode is the batch as a queue's message carries it.
func (b Batch) Encode() ([]byte, error) {
	return json.Marshal(batchJSON{Version: b.version(), Batch: b})
}

// DecodeBatch reads a batch a queue delivered. Numbers are kept as they were written, so its calls
// price as they did where they were made.
func DecodeBatch(data []byte) (Batch, error) {
	var b batchJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&b); err != nil {
		return Batch{}, fmt.Errorf("spend batch: %w", err)
	}
	if b.Version < 1 || b.Version > batchVersion {
		return Batch{}, fmt.Errorf("spend batch: version %d, want 1 to %d", b.Version, batchVersion)
	}
	if b.ID == "" || b.At.IsZero() {
		return Batch{}, errors.New("spend batch: no id or time")
	}
	for i := range b.Calls {
		b.Calls[i].Session = b.Session
	}
	return b.Batch, nil
}

// Queue carries the batches of the processes that publish them to those that consume them, which
// price their calls and write what they cost to the Repository. Delivery is at least once:
// Repository.Apply counts a batch once.
type Queue interface {
	// Publish sends a batch. An error leaves it to be sent again (with the same ID).
	Publish(ctx context.Context, b Batch) error
	// Consume hands the batches to handle until ctx is done. A batch handle fails is delivered again
	// later; a message that is no batch is dropped (and logged).
	Consume(ctx context.Context, handle func(context.Context, Batch) error) error
	// Close releases the queue's connections.
	Close() error
}

// Consume prices the calls of the batches of q with p and writes what they cost to repo, until ctx
// is done: what a process that consumes the queue runs. A batch that fails to be written is
// delivered again by the queue.
func Consume(ctx context.Context, q Queue, repo Repository, p cost.Pricer, logger *slog.Logger) error {
	err := q.Consume(ctx, func(ctx context.Context, b Batch) error {
		if err := repo.Apply(ctx, b.Tally(p)); err != nil {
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
