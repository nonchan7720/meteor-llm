package blockedtext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// rows keeps the rows it is given, after fails failures; block holds each write until it is closed or the
// write is given up.
type rows struct {
	mu    sync.Mutex
	rows  []Row
	tries int
	fails int
	block chan struct{}
}

func (r *rows) AddBlockedText(ctx context.Context, row Row) error {
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tries++
	if r.fails > 0 {
		r.fails--
		return errors.New("the database is down")
	}
	r.rows = append(r.rows, row)
	return nil
}

// logged is a log that is read once the writer is closed.
func logged() (*slog.Logger, *bytes.Buffer) {
	var out bytes.Buffer
	return slog.New(slog.NewTextHandler(&out, nil)), &out
}

const secretText = "MARKER-7f3a"

func TestWriter(t *testing.T) {
	t.Parallel()
	repo, s := &rows{}, sealer(t, "sk-1")
	logger, out := logged()
	w := NewWriter(repo, s, Retention{}, logger)
	for i := range 10 {
		c := call()
		c.ID = fmt.Sprint(i)
		w.Add(c, Texts{Refused: []string{secretText}})
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) != 10 || out.Len() != 0 {
		t.Fatalf("%d rows; %s", len(repo.rows), out)
	}
	seen := map[string]bool{}
	for i, row := range repo.rows {
		if got, err := s.open(row); err != nil || got.Refused[0] != secretText || row.Call.ID != fmt.Sprint(i) || seen[row.ID] {
			t.Errorf("row %d: %+v %v", i, got, err)
		}
		seen[row.ID] = true
	}
	w.Add(call(), Texts{Refused: []string{secretText}})
	if len(repo.rows) != 10 || !strings.Contains(out.String(), "stopping") || strings.Contains(out.String(), secretText) {
		t.Errorf("added once closed: %s", out)
	}
}

// Each row says when it expires: by the retention of the process that wrote it.
func TestWriterExpiry(t *testing.T) {
	t.Parallel()
	repo, s := &rows{}, sealer(t, "sk-1")
	logger, _ := logged()
	w := NewWriter(repo, s, Retention{Until: func(at time.Time) time.Time { return at.AddDate(0, 1, 0) }}, logger)
	c := call()
	w.Add(c, Texts{Refused: []string{secretText}})
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := repo.rows[0]
	if want := c.At.UTC().Truncate(time.Microsecond).AddDate(0, 1, 0); !row.ExpiresAt.Equal(want) {
		t.Errorf("expires %v, want %v", row.ExpiresAt, want)
	}
	if _, err := s.open(row); err != nil {
		t.Error(err)
	}
}

// A write that fails is tried again; a text that cannot be stored is lost, which the log says without it.
func TestWriterFails(t *testing.T) {
	t.Parallel()
	for fails, stored := range map[int]int{1: 1, writeTries: 0} {
		synctest.Test(t, func(t *testing.T) {
			repo := &rows{fails: fails}
			logger, out := logged()
			w := NewWriter(repo, sealer(t, "sk-1"), Retention{}, logger)
			w.Add(call(), Texts{Refused: []string{secretText}})
			if err := w.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(repo.rows) != stored {
				t.Errorf("%d failures: %d rows", fails, len(repo.rows))
			}
			if lost := strings.Contains(out.String(), "call_id=call-1"); lost != (stored == 0) || strings.Contains(out.String(), secretText) {
				t.Errorf("%d failures: logged %q", fails, out)
			}
		})
	}
}

// Add waits for nothing while the database does not answer, what waits is bounded, and so is the end.
func TestWriterStuck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo := &rows{block: make(chan struct{})}
		logger, out := logged()
		w := NewWriter(repo, sealer(t, "sk-1"), Retention{}, logger)
		start := time.Now()
		big := strings.Repeat("a", MaxBytes)
		const added = maxPendingBytes/MaxBytes + 10
		for range added {
			w.Add(call(), Texts{Refused: []string{big}})
		}
		if time.Since(start) != 0 {
			t.Errorf("Add waited %v", time.Since(start))
		}
		w.mu.Lock()
		pendingBytes := w.bytes
		w.mu.Unlock()
		if pendingBytes > maxPendingBytes {
			t.Errorf("%d bytes wait", pendingBytes)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := w.Close(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("closed with %v after %v", err, time.Since(start))
		}
		if n := strings.Count(out.String(), "is not stored"); n != added {
			t.Errorf("%d of %d said to be lost", n, added)
		}
	})
}

// What waits holds nothing of the call it is of but what is stored: not the body its texts are parts of, however
// short they are.
func TestWriterHoldsNoBody(t *testing.T) {
	t.Parallel()
	repo := &rows{block: make(chan struct{})}
	logger, out := logged()
	w := NewWriter(repo, sealer(t, "sk-1"), Retention{}, logger)
	for name, part := range map[string]func(string) (Call, Texts){
		"cut":   func(s string) (Call, Texts) { return call(), Texts{Refused: []string{s}} },
		"short": func(s string) (Call, Texts) { return call(), Texts{Refused: []string{s[:5]}} },
		"name":  func(s string) (Call, Texts) { return call(), Texts{Request: map[string]any{s[:3]: s[:3]}} },
		"model": func(s string) (Call, Texts) {
			c := call()
			c.Model = s[:3]
			return c, Texts{}
		},
	} {
		text, held := body(2 * MaxBytes)
		w.Add(part(text))
		text = ""
		if held() {
			t.Errorf("%s: the body is kept", name)
		}
		_ = text
	}
	close(repo.block)
	if err := w.Close(t.Context()); err != nil || len(repo.rows) != 4 || out.Len() != 0 {
		t.Errorf("%d rows, %v, %s", len(repo.rows), err, out)
	}
}

func TestWriterBoundsTheirNumber(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo := &rows{block: make(chan struct{})}
		logger, out := logged()
		w := NewWriter(repo, sealer(t, "sk-1"), Retention{}, logger)
		w.Add(call(), Texts{})
		synctest.Wait()
		for range maxPending + 5 {
			w.Add(call(), Texts{})
		}
		if n := strings.Count(out.String(), "too many"); n != 5 {
			t.Errorf("%d dropped", n)
		}
		close(repo.block)
		if err := w.Close(t.Context()); err != nil || len(repo.rows) != maxPending+1 {
			t.Errorf("%d rows, %v", len(repo.rows), err)
		}
	})
}

func TestNoWriter(t *testing.T) {
	t.Parallel()
	var w *Writer
	w.Add(call(), Texts{})
	if err := w.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

// The id a client chose for its call is not stored in the clear, nor does one of any length keep the row out.
func TestKeepNamesNoIDOfTheClient(t *testing.T) {
	t.Parallel()
	for _, id := range []string{strings.Repeat("é", 256), "call of " + secretText} {
		repo, s := &rows{}, sealer(t, "sk-1")
		logger, out := logged()
		w := NewWriter(repo, s, Retention{}, logger)
		req := &hook.Request{CallID: id, StartTime: time.Now(), Block: &hook.Block{GuardrailName: "g", Mode: "pre_call", Texts: []string{secretText}}}
		Keep(w, req, time.Now(), *req.Block)
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(repo.rows) != 1 || out.Len() != 0 {
			t.Fatalf("%d rows; %s", len(repo.rows), out)
		}
		row := repo.rows[0]
		if got, err := s.open(row); err != nil || got.Refused[0] != secretText {
			t.Errorf("%+v %v", got, err)
		}
		if row.Call.ID != callback.CallID(req) || len(row.Call.ID) != 36 {
			t.Errorf("stored as %q, logged as %q", row.Call.ID, callback.CallID(req))
		}
	}
}
