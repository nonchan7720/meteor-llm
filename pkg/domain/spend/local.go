package spend

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrLocalQueueFull is the error of a publish to a LocalQueue that holds its bound of calls.
var ErrLocalQueueFull = errors.New("spend: the queue in the process is full")

// ErrLocalQueueClosed is the error of a publish to a LocalQueue that is closed.
var ErrLocalQueueClosed = errors.New("spend: the queue in the process is closed")

// localRetry is how long a LocalQueue waits to hand again a batch its handler failed.
const localRetry = time.Second

// LocalQueue is a Queue in the process: what a Tracker without a queue of its own publishes to and
// consumes itself, so that its batches are written as a queue's consumer writes them. It holds its
// batches in memory, at most max calls of them, and hands them, one at a time and oldest first, to
// one consumer; a batch the handler fails is handed again (after localRetry). What it holds is lost
// with the process.
type LocalQueue struct {
	max int

	mu      sync.Mutex
	batches []Batch
	calls   int
	closed  bool
	// err is the failure of the last batch handled, while it is handed again
	err error
	// waiters are the Waits to tell once the queue is empty, or a batch fails
	waiters []chan error
	// ready is signaled when a batch is published or the queue closed
	ready chan struct{}
}

var _ Queue = (*LocalQueue)(nil)

// NewLocalQueue is an empty LocalQueue that holds at most limit calls.
func NewLocalQueue(limit int) *LocalQueue {
	return &LocalQueue{max: limit, ready: make(chan struct{}, 1)}
}

// Publish queues the batch. It fails, keeping nothing, once the queue holds its bound of calls (a
// batch of more calls than the bound is queued only into an empty queue), or once it is closed.
func (q *LocalQueue) Publish(_ context.Context, b Batch) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrLocalQueueClosed
	}
	if len(q.batches) > 0 && q.calls+len(b.Calls) > q.max {
		return ErrLocalQueueFull
	}
	q.batches = append(q.batches, b)
	q.calls += len(b.Calls)
	q.signal()
	return nil
}

// signal wakes the consumer; q.mu is held.
func (q *LocalQueue) signal() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// Consume hands the batches to handle until ctx is done, or the queue is closed and empty.
func (q *LocalQueue) Consume(ctx context.Context, handle func(context.Context, Batch) error) error {
	for {
		q.mu.Lock()
		if len(q.batches) == 0 {
			q.tell(nil)
			closed := q.closed
			q.mu.Unlock()
			if closed {
				return nil
			}
			select {
			case <-q.ready:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		b := q.batches[0]
		q.mu.Unlock()

		err := handle(ctx, b)
		q.mu.Lock()
		if err != nil {
			q.err = err
			q.tell(err)
			q.mu.Unlock()
			select {
			case <-time.After(localRetry):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		q.err = nil
		q.batches[0] = Batch{}
		q.batches = q.batches[1:]
		q.calls -= len(b.Calls)
		q.mu.Unlock()
	}
}

// tell tells the waiters err (nil: the queue is empty); q.mu is held.
func (q *LocalQueue) tell(err error) {
	for _, w := range q.waiters {
		w <- err
	}
	q.waiters = nil
}

// Wait waits until the queue is empty, until ctx is done. It returns the failure of a batch the
// handler failed (which the queue still holds).
func (q *LocalQueue) Wait(ctx context.Context) error {
	q.mu.Lock()
	if len(q.batches) == 0 {
		q.mu.Unlock()
		return nil
	}
	if q.err != nil {
		err := q.err
		q.mu.Unlock()
		return err
	}
	w := make(chan error, 1)
	q.waiters = append(q.waiters, w)
	q.mu.Unlock()
	select {
	case err := <-w:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close stops the queue taking batches: its consumer ends once it handed those it holds.
func (q *LocalQueue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.signal()
	return nil
}
