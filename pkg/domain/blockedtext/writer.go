package blockedtext

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// The bounds of a Writer: how many calls wait to be stored, how many bytes they hold in all, how often one is
// tried, how long a try takes, and how long the first wait between two is, which doubles.
const (
	maxPending      = 1000
	maxPendingBytes = 64 << 20
	writeTries      = 3
	writeTimeout    = 10 * time.Second
	writeBackoff    = 500 * time.Millisecond
)

// Writer stores refused calls in the background: Add never waits. What cannot be stored is lost, and
// logged without its text. What waits is encrypted already, so that it holds its own bytes and nothing else:
// a text, even a short one, may be a part of a body of many megabytes.
type Writer struct {
	repo      Repository
	sealer    *Sealer
	retention Retention
	logger    *slog.Logger

	mu      sync.Mutex
	pending []Row
	bytes   int
	closed  bool
	// wake tells the worker of a call added, or of the end
	wake chan struct{}
	done chan struct{}
	// ctx is canceled to give up what is being stored
	ctx    context.Context
	cancel context.CancelFunc
}

// size is how many bytes r holds, in about.
func (r Row) size() int {
	return len(r.Sealed) + len(r.ID) + len(r.Call.ID) + len(r.KeyHash) + len(r.KeyAlias) + len(r.UserID) + len(r.TeamID) +
		len(r.GuardrailName) + len(r.Mode) + len(r.CallType) + len(r.Model)
}

// NewWriter returns a Writer to repo of calls encrypted by sealer, which may be deleted when r says. Close it.
func NewWriter(repo Repository, sealer *Sealer, r Retention, logger *slog.Logger) *Writer {
	w := &Writer{repo: repo, sealer: sealer, retention: r, logger: logger, wake: make(chan struct{}, 1), done: make(chan struct{})}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	safego.Go(w.run)
	return w
}

// Add encrypts the texts of the refused call c, within MaxBytes, and stores them in the background. It keeps
// nothing it is given. A nil Writer stores nothing.
func (w *Writer) Add(c Call, texts Texts) {
	if w == nil {
		return
	}
	// a queue that is full costs no encryption
	if err := w.add(Row{}, true); err != nil {
		w.lost(c, err)
		return
	}
	if w.retention.Until != nil {
		c.ExpiresAt = w.retention.Until(c.At)
	}
	texts, _ = texts.Bounded()
	row, err := w.sealer.Seal(ids.UUID(), c, texts)
	if err == nil {
		err = w.add(row, false)
	}
	if err != nil {
		w.lost(c, err)
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// add makes row wait to be stored, or says why it cannot; with probe it only says so.
func (w *Writer) add(row Row, probe bool) error {
	size := row.size()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.closed:
		return errors.New("the proxy is stopping")
	case len(w.pending) >= maxPending || w.bytes+size > maxPendingBytes:
		return errors.New("too many wait to be stored")
	case probe:
		return nil
	}
	w.pending = append(w.pending, row)
	w.bytes += size
	return nil
}

// lost logs that the texts of c are not stored.
func (w *Writer) lost(c Call, err error) {
	w.logger.Error("the text of a blocked call is not stored", "call_id", c.ID, "guardrail", c.GuardrailName, "error", err)
}

func (w *Writer) run() {
	defer close(w.done)
	for {
		row, ok, closed := w.next()
		switch {
		case ok:
			if err := w.store(row); err != nil {
				w.lost(row.Call, err)
			}
		case closed:
			return
		default:
			<-w.wake
		}
	}
}

func (w *Writer) next() (row Row, ok, closed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		w.pending = nil
		return Row{}, false, w.closed
	}
	row = w.pending[0]
	// the row is not kept by the slice
	w.pending[0] = Row{}
	w.pending = w.pending[1:]
	w.bytes -= row.size()
	return row, true, false
}

// store writes row. No error of it says the text: the repository is given what is encrypted.
func (w *Writer) store(row Row) error {
	var err error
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
