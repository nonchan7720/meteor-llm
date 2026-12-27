package converse

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Reasons a ConverseStream's body breaks.
const (
	// BrokenUndecodable: an event of the body does not decode as an AWS event stream message.
	BrokenUndecodable = "undecodable"
	// BrokenUndecoded: the body ends inside an event.
	BrokenUndecoded = "undecoded"
	// BrokenNoEvents: the body ends without an event.
	BrokenNoEvents = "no_events"
	// BrokenUnknown: the body ends whole, but none of its events is of a type of the stream.
	BrokenUnknown = "unknown"
	// BrokenIncomplete: the connection closes before the body's end.
	BrokenIncomplete = "incomplete"
	// BrokenTimeout: nothing comes for longer than the deployment's timeout.
	BrokenTimeout = "timeout"
	// BrokenConnection: reading the body fails otherwise.
	BrokenConnection = "connection"
)

// BrokenStream is how the body of a ConverseStream broke, as LiteLLM's AWS event stream decoder
// (EventStreamTally) and its HTTP transport see it.
type BrokenStream struct {
	Reason string `json:"reason"`
	// Events is the number of events decoded; Received the bytes of the body read, Undecoded those
	// after the last event decoded.
	Events    int   `json:"events"`
	Received  int64 `json:"received"`
	Undecoded int64 `json:"undecoded,omitempty"`
	// ParserError is botocore's class of the decoding failure (ChecksumMismatch, ...).
	ParserError string `json:"parserError,omitempty"`
	// Types are the types of the events of a stream of unknown ones, in order, "<missing>" for none.
	Types []string `json:"types,omitempty"`
	// ContentType and RequestID are the response's headers, nil when absent.
	ContentType *string `json:"contentType,omitempty"`
	RequestID   *string `json:"requestId,omitempty"`
	// Chunked is whether the body was chunked rather than of a given length.
	Chunked bool `json:"chunked,omitempty"`
	// Error is the failure reading the body.
	Error string `json:"error,omitempty"`
}

// Failure is the error the broken body fails the call with: the status and exception class LiteLLM
// answers it with (a BedrockError(502) for a body that does not decode, a connection error or a
// timeout for one that does not arrive) and meteor-llm's message.
func (b BrokenStream) Failure() error {
	detail := fmt.Sprintf("content-type %s, x-amzn-requestid %s, %d bytes received", optionalHeader(b.ContentType), optionalHeader(b.RequestID), b.Received)
	var message string
	switch b.Reason {
	case BrokenUndecodable:
		message = fmt.Sprintf("the stream answered HTTP 200 but its body stopped decoding as an AWS event stream after %d events (%s; %s)", b.Events, b.ParserError, detail)
	case BrokenNoEvents:
		message = fmt.Sprintf("the stream answered HTTP 200 but its body held no events (%s)", detail)
	case BrokenUnknown:
		message = fmt.Sprintf("the stream answered HTTP 200 but none of its %d events is of a known type (%s; %s)", b.Events, strings.Join(b.Types, ", "), detail)
	case BrokenUndecoded:
		message = fmt.Sprintf("the stream ended with %d undecoded bytes after %d events (%s)", b.Undecoded, b.Events, detail)
	case BrokenTimeout:
		return failure(408, "Timeout", "Bedrock: timed out waiting for the stream's next event")
	case BrokenIncomplete:
		if b.Chunked {
			return failure(500, "APIConnectionError", "Bedrock: connection error: the stream's body ended before its last chunk")
		}
		return failure(500, "APIConnectionError", "Bedrock: connection error: the stream's body ended before its Content-Length")
	default:
		return failure(500, "APIConnectionError", "Bedrock: connection error: "+b.Error)
	}
	// the BedrockError(502) reaches LiteLLM's logs and router unmapped, its message mapped
	status, _, message := MapError(502, message)
	return failure(status, "BedrockError", message)
}

// failure is the error of a status, LiteLLM exception class and message.
func failure(status int, class, message string) error {
	return &hook.HTTPError{StatusCode: status, Class: class, Detail: message}
}

// optionalHeader is a header's value quoted, for a message, or that it was absent.
func optionalHeader(s *string) string {
	if s == nil {
		return "absent"
	}
	return strconv.Quote(*s)
}
