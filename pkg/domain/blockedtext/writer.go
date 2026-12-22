package blockedtext

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// The bounds of a Writer: how many calls wait to be stored, how much text they hold in all, how often one is
// tried, how long a try takes, and how long the first wait between two is, which doubles.
const (
	maxPending      = 1000
	maxPendingBytes = 64 << 20
	writeTries      = 3
	writeTimeout    = 10 * time.Second
	writeBackoff    = 500 * time.Millisecond
)

// Writer stores refused calls in the background: Add never waits. What cannot be stored is lost, and
// logged without its text.
type Writer struct {
	repo   Repository
	sealer *Sealer
	logger *slog.Logger

	mu      sync.Mutex
	pending []pending
	bytes   int
	closed  bool
	// wake tells the worker of a call added, or of the end
	wake chan struct{}
	done chan struct{}
	// ctx is canceled to give up what is being stored
	ctx    context.Context
	cancel context.CancelFunc
}

type pending struct {
	call  Call
	texts Texts
	bytes int
}

// NewWriter returns a Writer to repo of calls encrypted by sealer. Close it.
func NewWriter(repo Repository, sealer *Sealer, logger *slog.Logger) *Writer {
	w := &Writer{repo: repo, sealer: sealer, logger: logger, wake: make(chan struct{}, 1), done: make(chan struct{})}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	go w.run()
	return w
}

// Add stores the refused call c with its texts, within MaxBytes, in the background. Nothing of texts may
// change afterwards. A nil Writer stores nothing.
func (w *Writer) Add(c Call, texts Texts) {
	if w == nil {
		return
	}
	texts, size := texts.Bounded()
	p := pending{call: c, texts: texts, bytes: size}
	w.mu.Lock()
	why := ""
	switch {
	case w.closed:
		why = "the proxy is stopping"
	case len(w.pending) >= maxPending || w.bytes+p.bytes > maxPendingBytes:
		why = "too many wait to be stored"
	default:
		w.pending = append(w.pending, p)
		w.bytes += p.bytes
	}
	w.mu.Unlock()
	if why != "" {
		w.lost(c, errors.New(why))
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// lost logs that the texts of c are not stored.
func (w *Writer) lost(c Call, err error) {
	w.logger.Error("the text of a blocked call is not stored", "call_id", c.ID, "guardrail", c.GuardrailName, "error", err)
}

func (w *Writer) run() {
	defer close(w.done)
	for {
		p, ok, closed := w.next()
		switch {
		case ok:
			if err := w.store(p); err != nil {
				w.lost(p.call, err)
			}
		case closed:
			return
		default:
			<-w.wake
		}
	}
}

func (w *Writer) next() (p pending, ok, closed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		w.pending = nil
		return pending{}, false, w.closed
	}
	p = w.pending[0]
	// the text is not kept by the slice
	w.pending[0] = pending{}
	w.pending = w.pending[1:]
	w.bytes -= p.bytes
	return p, true, false
}

// store encrypts and writes p. No error of it says the text: the repository is given what is encrypted.
func (w *Writer) store(p pending) error {
	row, err := w.sealer.Seal(ids.UUID(), p.call, p.texts)
	if err != nil {
		return err
	}
	for try := range writeTries {
		if try > 0 {
			select {
			case <-time.After(writeBackoff << (try - 1)):
			case <-w.ctx.Done():
				return w.ctx.Err()
			}
		}
		ctx, cancel := context.WithTimeout(w.ctx, writeTimeout)
		err = w.repo.AddBlockedText(ctx, row)
		cancel()
		if err == nil || w.ctx.Err() != nil {
			return err
		}
	}
	return err
}

// Close stores what waits, until ctx ends. A nil Writer has nothing to store.
func (w *Writer) Close(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	defer w.cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
	}
	// what waits is given up, each logged
	w.cancel()
	<-w.done
	return ctx.Err()
}
