package converse_test

import (
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
)

// TestBrokenStreamFailure: a broken ConverseStream ends with the status LiteLLM answers it with, and a
// message the logs group as LiteLLM's.
func TestBrokenStreamFailure(t *testing.T) {
	t.Parallel()
	ct := "application/vnd.amazon.eventstream"
	rid := "req-1"
	for _, tt := range []struct {
		name   string
		b      converse.BrokenStream
		status int
		msg    string
	}{
		{"undecoded", converse.BrokenStream{Reason: converse.BrokenUndecoded, Events: 2, Received: 336, Undecoded: 69, ContentType: &ct}, 502,
			"Bedrock: the stream ended with 69 undecoded bytes after 2 events " +
				`(content-type "application/vnd.amazon.eventstream", x-amzn-requestid absent, 336 bytes received)`},
		{"undecodable", converse.BrokenStream{Reason: converse.BrokenUndecodable, ParserError: "ChecksumMismatch", Events: 2, Received: 405, ContentType: &ct}, 502,
			"Bedrock: the stream answered HTTP 200 but its body stopped decoding as an AWS event stream after 2 events " +
				`(ChecksumMismatch; content-type "application/vnd.amazon.eventstream", x-amzn-requestid absent, 405 bytes received)`},
		{"no events", converse.BrokenStream{Reason: converse.BrokenNoEvents, ContentType: &ct, RequestID: &rid}, 502,
			"Bedrock: the stream answered HTTP 200 but its body held no events " +
				`(content-type "application/vnd.amazon.eventstream", x-amzn-requestid "req-1", 0 bytes received)`},
		{"unknown events", converse.BrokenStream{Reason: converse.BrokenUnknown, Events: 2, Types: []string{"<missing>", "ping"}}, 502,
			"Bedrock: the stream answered HTTP 200 but none of its 2 events is of a known type " +
				`(<missing>, ping; content-type absent, x-amzn-requestid absent, 0 bytes received)`},
		{"incomplete chunked", converse.BrokenStream{Reason: converse.BrokenIncomplete, Chunked: true}, 500,
			"Bedrock: connection error: the stream's body ended before its last chunk"},
		{"incomplete length", converse.BrokenStream{Reason: converse.BrokenIncomplete}, 500,
			"Bedrock: connection error: the stream's body ended before its Content-Length"},
		{"timeout", converse.BrokenStream{Reason: converse.BrokenTimeout}, 408,
			"Bedrock: timed out waiting for the stream's next event"},
		{"connection", converse.BrokenStream{Reason: converse.BrokenConnection, Error: "read tcp: connection reset by peer"}, 500,
			"Bedrock: connection error: read tcp: connection reset by peer"},
	} {
		status, msg := failureOf(t, tt.b)
		if status != tt.status || msg != tt.msg {
			t.Errorf("%s: %d %s\nwant %d %s", tt.name, status, msg, tt.status, tt.msg)
		}
	}
}

// The logs group each broken stream as LiteLLM's message for it: only the status and message reach
// them from a stream's failure event.
func TestBrokenStreamFailureIsLoggedAsLiteLLMs(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		b              converse.BrokenStream
		class, litellm string
	}{
		{converse.BrokenStream{Reason: converse.BrokenUndecoded}, "BedrockError", "litellm.BadGatewayError: BedrockException - Bedrock stream ended with 69 undecoded bytes"},
		{converse.BrokenStream{Reason: converse.BrokenIncomplete, Chunked: true}, "APIConnectionError", "litellm.APIConnectionError: BedrockException - Response payload is not completed: " +
			"<TransferEncodingError: 400, message='Not enough data to satisfy transfer length header.'>"},
		{converse.BrokenStream{Reason: converse.BrokenIncomplete}, "APIConnectionError", "litellm.APIConnectionError: BedrockException - Response payload is not completed: " +
			"<ContentLengthError: 400, message='Not enough data to satisfy content length header.'>"},
		{converse.BrokenStream{Reason: converse.BrokenTimeout}, "Timeout", "litellm.Timeout: APITimeoutError - Request timed out. Error_str: Timeout on reading data from socket"},
		{converse.BrokenStream{Reason: converse.BrokenConnection, Error: "EOF"}, "APIConnectionError", "litellm.APIConnectionError: BedrockException - EOF"},
	} {
		err := tt.b.Failure()
		he, _ := errors.AsType[*hook.HTTPError](err)
		status, msg := failureOf(t, tt.b)
		if he.Class != tt.class {
			t.Errorf("%s: class %s, want %s", msg, he.Class, tt.class)
		}
		if g, w := callback.NormalizedError(status, he.Class, msg), callback.NormalizedError(status, tt.class, tt.litellm); g != w {
			t.Errorf("%s: logged as %s, LiteLLM's as %s", msg, g, w)
		}
		if p := translatetest.Pythonisms(msg); len(p) > 0 {
			t.Errorf("%s says %q", msg, p)
		}
	}
}

// failureOf is the status and message of the broken stream's failure.
func failureOf(t *testing.T, b converse.BrokenStream) (int, string) {
	t.Helper()
	he, ok := errors.AsType[*hook.HTTPError](b.Failure())
	if !ok {
		t.Fatalf("%+v: failure %v is no HTTP error", b, b.Failure())
	}
	msg, _ := he.MessageAndFields()
	return he.StatusCode, msg
}
