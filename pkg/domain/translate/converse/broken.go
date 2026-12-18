package converse

import (
	"fmt"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Reasons a ConverseStream's body breaks.
const (
	// BrokenUndecodable: an event of the body does not decode as an AWS event stream message.
	BrokenUndecodable = "undecodable"
	// BrokenUndecoded: the body ends inside an event.
	BrokenUndecoded = "undecoded"
	// BrokenNoEvents: the body ends without an event.
	BrokenNoEvents = "no_events"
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
	// ContentType and RequestID are the response's headers, nil when absent.
	ContentType *string `json:"contentType,omitempty"`
	RequestID   *string `json:"requestId,omitempty"`
	// Chunked is whether the body was chunked rather than of a given length.
	Chunked bool `json:"chunked,omitempty"`
	// Error is the failure reading the body.
	Error string `json:"error,omitempty"`
}

// Failure is the status and the message of the exception LiteLLM's stream raises for the broken
// body, through its exception mapping: a BedrockError(502) of EventStreamTally.undecoded_stream for
// a body that does not decode, the httpx error its aiohttp transport raises for one that does not
// arrive (an APIConnectionError, a Timeout). A connection failure other than an incomplete body
// carries Go's error text where LiteLLM has aiohttp's.
func (b BrokenStream) Failure() (int, string) {
	detail := fmt.Sprintf("content-type=%s, x-amzn-requestid=%s, %d bytes received", cvOptionalRepr(b.ContentType), cvOptionalRepr(b.RequestID), b.Received)
	var message string
	switch b.Reason {
	case BrokenUndecodable:
		message = fmt.Sprintf("Bedrock answered the stream with HTTP 200 but its body stopped decoding as an AWS event stream after %d events (%s, %s)", b.Events, b.ParserError, detail)
	case BrokenNoEvents:
		message = fmt.Sprintf("Bedrock answered the stream with HTTP 200 but its body decoded to no events (%s)", detail)
	case BrokenUndecoded:
		message = fmt.Sprintf("Bedrock stream ended with %d undecoded bytes after %d events (%s)", b.Undecoded, b.Events, detail)
	case BrokenTimeout:
		return 408, "litellm.Timeout: APITimeoutError - Request timed out. Error_str: Timeout on reading data from socket"
	case BrokenIncomplete:
		cause := "<ContentLengthError: 400, message='Not enough data to satisfy content length header.'>"
		if b.Chunked {
			cause = "<TransferEncodingError: 400, message='Not enough data to satisfy transfer length header.'>"
		}
		return 500, "litellm.APIConnectionError: BedrockException - Response payload is not completed: " + cause
	default:
		return 500, "litellm.APIConnectionError: BedrockException - " + b.Error
	}
	status, _, msg := MapError(502, message)
	return status, msg
}

// cvOptionalRepr is Python's repr of an optional str.
func cvOptionalRepr(s *string) string {
	if s == nil {
		return "None"
	}
	return pyvalue.PyStrRepr(*s)
}
