package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// tallyReader reads a stream's body: it counts the bytes read, keeps the failure reading it (not its
// end), and arms the idle timer around each read.
type tallyReader struct {
	r    io.Reader
	idle *idleTimer
	n    int64
	err  error
}

func (t *tallyReader) Read(p []byte) (int, error) {
	t.idle.arm()
	n, err := t.r.Read(p)
	t.idle.disarm()
	t.n += int64(n)
	if err != nil && err != io.EOF && t.err == nil {
		t.err = err
	}
	return n, err
}

// idleTimer cancels a context when it is armed for longer than its timeout: from its start (for the
// answer's headers) and while reading the body. A nil idleTimer never expires.
type idleTimer struct {
	timeout  time.Duration
	timer    *time.Timer
	fired    atomic.Bool
	cancelFn context.CancelFunc
}

func newIdleTimer(ctx context.Context, timeout time.Duration) (context.Context, *idleTimer) {
	ctx, cancel := context.WithCancel(ctx)
	t := &idleTimer{timeout: timeout, cancelFn: cancel}
	t.timer = time.AfterFunc(timeout, safego.Guarded(func() { t.fired.Store(true); cancel() }))
	return ctx, t
}

func (t *idleTimer) arm() {
	if t != nil && !t.fired.Load() {
		t.timer.Reset(t.timeout)
	}
}

func (t *idleTimer) disarm() {
	if t != nil {
		t.timer.Stop()
	}
}

func (t *idleTimer) expired() bool { return t != nil && t.fired.Load() }

func (t *idleTimer) cancel() {
	if t == nil {
		return
	}
	t.timer.Stop()
	t.cancelFn()
}

// readErrorBody is a provider's body whose read failures are llm.ReadErrors.
type readErrorBody struct {
	tally tallyReader
	close func() error
	// failed is the first failure reading the body
	failed *llm.ReadError
}

func newReadErrorBody(body io.ReadCloser, idle *idleTimer) *readErrorBody {
	return &readErrorBody{
		tally: tallyReader{r: body, idle: idle},
		close: func() error {
			err := body.Close()
			idle.cancel()
			return err
		},
	}
}

func (b *readErrorBody) Read(p []byte) (int, error) {
	n, err := b.tally.Read(p)
	if err == nil || err == io.EOF {
		return n, err
	}
	re := &llm.ReadError{Kind: llm.ReadFailed, Err: err}
	switch {
	case b.tally.idle.expired():
		re.Kind, re.Timeout, re.Err = llm.ReadTimeout, b.tally.idle.timeout, context.DeadlineExceeded
	case errors.Is(err, io.ErrUnexpectedEOF):
		re.Kind = llm.ReadIncomplete
	}
	if b.failed == nil {
		b.failed = re
	}
	return n, re
}

func (b *readErrorBody) Close() error { return b.close() }

// bodyWatch keeps the failure reading the body of a response the AWS SDK reads.
type bodyWatch struct {
	idle *idleTimer
	body *readErrorBody
}

// failure is the failure reading the body, nil if none; it is read once the SDK is done with it.
func (w *bodyWatch) failure() *llm.ReadError {
	if w.body == nil {
		return nil
	}
	return w.body.failed
}

// watchedClient is an AWS SDK HTTP client whose response bodies a bodyWatch watches: their read
// failures are llm.ReadErrors, and each read is bounded by the idle timer.
type watchedClient struct {
	inner interface {
		Do(*http.Request) (*http.Response, error)
	}
	watch *bodyWatch
}

func (c watchedClient) Do(r *http.Request) (*http.Response, error) {
	resp, err := c.inner.Do(r)
	if err != nil {
		return resp, err
	}
	c.watch.body = newReadErrorBody(resp.Body, c.watch.idle)
	resp.Body = c.watch.body
	return resp, nil
}
