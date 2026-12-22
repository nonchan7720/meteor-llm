// Package batch is LiteLLM's CustomBatchLogger: log events are queued and sent in batches, when the
// queue reaches the batch size and every flush interval; Close sends what is left.
package batch

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"
)

// DefaultMaxQueue caps the queue when sends keep failing and events are requeued (LiteLLM's
// CustomBatchLogger.DEFAULT_MAX_QUEUE_SIZE); the oldest events are dropped beyond it.
const DefaultMaxQueue = 50_000

// SendFunc sends one batch and returns the events to keep for the next flush (none when they were
// delivered, or dropped for good).
type SendFunc[T any] func(ctx context.Context, items []T) (requeue []T)

// Options configure a Batcher. Zero values take the defaults.
type Options struct {
	Size     int
	Interval time.Duration
	MaxQueue int
}

// Batcher queues events and sends them in batches.
type Batcher[T any] struct {
	send SendFunc[T]
	opts Options

	mu     sync.Mutex
	queue  []T
	closed bool

	flushMu   sync.Mutex
	ctx       context.Context // of the periodic flush; cancelled when Close runs out of time
	cancel    context.CancelFunc
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// New starts a batcher that flushes every opts.Interval.
func New[T any](send SendFunc[T], opts Options) *Batcher[T] {
	if opts.Size <= 0 {
		opts.Size = DefaultSize()
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval()
	}
	if opts.MaxQueue <= 0 {
		opts.MaxQueue = DefaultMaxQueue
	}
	b := &Batcher[T]{send: send, opts: opts, stop: make(chan struct{}), done: make(chan struct{})}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	go b.run()
	return b
}

func (b *Batcher[T]) run() {
	defer close(b.done)
	t := time.NewTicker(b.opts.Interval)
	defer t.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-t.C:
			b.Flush(b.ctx)
		}
	}
}

// Add queues an event, and sends the queue once it holds a full batch (or at once after Close).
func (b *Batcher[T]) Add(ctx context.Context, item T) {
	b.mu.Lock()
	b.queue = append(b.queue, item)
	full := b.closed || len(b.queue) >= b.opts.Size
	b.mu.Unlock()
	if full {
		b.Flush(ctx)
	}
}

// Len is the number of queued events.
func (b *Batcher[T]) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue)
}

// Flush sends the queue in batches of the batch size. It stops at the first batch that is
// requeued, which waits for the next flush.
func (b *Batcher[T]) Flush(ctx context.Context) {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()
	for {
		b.mu.Lock()
		n := min(len(b.queue), b.opts.Size)
		items := b.queue[:n:n]
		b.queue = b.queue[n:]
		b.mu.Unlock()
		if n == 0 {
			return
		}
		requeue := b.send(ctx, items)
		if len(requeue) == 0 {
			continue
		}
		b.mu.Lock()
		b.queue = append(requeue, b.queue...)
		if over := len(b.queue) - b.opts.MaxQueue; over > 0 {
			b.queue = b.queue[over:]
		}
		b.mu.Unlock()
		return
	}
}

// Close stops the periodic flush and sends what is queued. Events added later are sent at once.
// When ctx ends first, a periodic flush still sending is cancelled with it.
func (b *Batcher[T]) Close(ctx context.Context) error {
	stop := context.AfterFunc(ctx, b.cancel)
	defer stop()
	b.closeOnce.Do(func() {
		close(b.stop)
		<-b.done
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
	})
	b.Flush(ctx)
	return ctx.Err()
}

// DefaultSize is LiteLLM's DEFAULT_BATCH_SIZE (env DEFAULT_BATCH_SIZE, 512).
func DefaultSize() int { return EnvInt("DEFAULT_BATCH_SIZE", 512) }

// DefaultInterval is LiteLLM's DEFAULT_FLUSH_INTERVAL_SECONDS (env DEFAULT_FLUSH_INTERVAL_SECONDS, 5).
func DefaultInterval() time.Duration {
	return time.Duration(EnvInt("DEFAULT_FLUSH_INTERVAL_SECONDS", 5)) * time.Second
}

// EnvInt returns the integer in the environment variable name, or def when it is unset or not an
// integer.
func EnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// Env is Python's os.getenv(name, def): def only when the variable is unset. One set to an empty
// text is used as it is, as LiteLLM's callbacks use theirs.
func Env(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}
