package llm_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func TestReadError(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err     *llm.ReadError
		message string
		status  int
	}{
		{&llm.ReadError{Kind: llm.ReadIncomplete, Err: io.ErrUnexpectedEOF},
			"reading the provider's response: the connection closed before the response was complete", 500},
		{&llm.ReadError{Kind: llm.ReadTimeout, Timeout: 2 * time.Second, Err: context.DeadlineExceeded},
			"reading the provider's response: nothing came for 2s", 408},
		{&llm.ReadError{Kind: llm.ReadFailed, Err: errors.New("connection reset by peer")},
			"reading the provider's response: connection reset by peer", 500},
	} {
		if got := tt.err.Error(); got != tt.message {
			t.Errorf("%v: %q, want %q", tt.err.Kind, got, tt.message)
		}
		if got := tt.err.Status(); got != tt.status {
			t.Errorf("%v: status %d, want %d", tt.err.Kind, got, tt.status)
		}
	}
	timeout := &llm.ReadError{Kind: llm.ReadTimeout, Err: context.DeadlineExceeded}
	if !errors.Is(timeout, context.DeadlineExceeded) {
		t.Error("a read timeout is not a deadline exceeded")
	}
}
