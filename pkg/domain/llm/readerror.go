package llm

import (
	"fmt"
	"io"
	"time"
)

// ReadKind is how reading a provider's response body failed.
type ReadKind int

const (
	// ReadFailed: the connection failed otherwise.
	ReadFailed ReadKind = iota
	// ReadIncomplete: the body ended before its length (or its last chunk).
	ReadIncomplete
	// ReadTimeout: nothing came for longer than the deployment's timeout.
	ReadTimeout
	// ReadEnded: the body of a stream ended, but not the stream: Err says what is missing.
	ReadEnded
	// ReadUnfinished: a chat stream ended cleanly before its finish reason: Err says so.
	ReadUnfinished
)

// ReadError is a failure reading a provider's response body, once its headers came.
type ReadError struct {
	Kind ReadKind
	// Timeout is the timeout that passed, for a ReadTimeout.
	Timeout time.Duration
	Err     error
}

func (e *ReadError) Error() string {
	switch e.Kind {
	case ReadTimeout:
		return fmt.Sprintf("reading the provider's response: nothing came for %s", e.Timeout)
	case ReadIncomplete:
		return "reading the provider's response: the connection closed before the response was complete"
	case ReadEnded, ReadUnfinished:
		return e.Err.Error()
	}
	return "reading the provider's response: " + e.Err.Error()
}

func (e *ReadError) Unwrap() error { return e.Err }

// Status is the HTTP status the failure answers a call with: 408 for a timeout, else 500.
func (e *ReadError) Status() int {
	if e.Kind == ReadTimeout {
		return 408
	}
	return 500
}

// RelayedBody is the body of a provider's stream that the proxy relays as server-sent events of its
// own making (Bedrock's event streams): a failure of the provider's stream ends those events with one
// that says so, which tells only part of it. Failure is that failure once the event that reports it
// was read (nil before, or if the stream did not fail): a *ReadError when reading the provider's body
// failed, else the exception the provider ended its stream with.
type RelayedBody interface {
	io.ReadCloser
	Failure() error
}
