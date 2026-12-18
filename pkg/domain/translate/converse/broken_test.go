package converse_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
)

// TestBrokenStreamFailure: the error a broken ConverseStream ends with is LiteLLM's (the messages
// are those LiteLLM's proxy answered the compat cases with).
func TestBrokenStreamFailure(t *testing.T) {
	ct := "application/vnd.amazon.eventstream"
	rid := "req-1"
	for _, tt := range []struct {
		name   string
		b      converse.BrokenStream
		status int
		msg    string
	}{
		{"undecoded", converse.BrokenStream{Reason: converse.BrokenUndecoded, Events: 2, Received: 336, Undecoded: 69, ContentType: &ct}, 502,
			"litellm.BadGatewayError: BedrockException - Bedrock stream ended with 69 undecoded bytes after 2 events " +
				"(content-type='application/vnd.amazon.eventstream', x-amzn-requestid=None, 336 bytes received)"},
		{"undecodable", converse.BrokenStream{Reason: converse.BrokenUndecodable, ParserError: "ChecksumMismatch", Events: 2, Received: 405, ContentType: &ct}, 502,
			"litellm.BadGatewayError: BedrockException - Bedrock answered the stream with HTTP 200 but its body stopped decoding as an AWS " +
				"event stream after 2 events (ChecksumMismatch, content-type='application/vnd.amazon.eventstream', x-amzn-requestid=None, 405 bytes received)"},
		{"no events", converse.BrokenStream{Reason: converse.BrokenNoEvents, ContentType: &ct, RequestID: &rid}, 502,
			"litellm.BadGatewayError: BedrockException - Bedrock answered the stream with HTTP 200 but its body decoded to no events " +
				"(content-type='application/vnd.amazon.eventstream', x-amzn-requestid='req-1', 0 bytes received)"},
		{"incomplete chunked", converse.BrokenStream{Reason: converse.BrokenIncomplete, Chunked: true}, 500,
			"litellm.APIConnectionError: BedrockException - Response payload is not completed: " +
				"<TransferEncodingError: 400, message='Not enough data to satisfy transfer length header.'>"},
		{"incomplete length", converse.BrokenStream{Reason: converse.BrokenIncomplete}, 500,
			"litellm.APIConnectionError: BedrockException - Response payload is not completed: " +
				"<ContentLengthError: 400, message='Not enough data to satisfy content length header.'>"},
		{"timeout", converse.BrokenStream{Reason: converse.BrokenTimeout}, 408,
			"litellm.Timeout: APITimeoutError - Request timed out. Error_str: Timeout on reading data from socket"},
		{"connection", converse.BrokenStream{Reason: converse.BrokenConnection, Error: "read tcp: connection reset by peer"}, 500,
			"litellm.APIConnectionError: BedrockException - read tcp: connection reset by peer"},
	} {
		status, msg := tt.b.Failure()
		if status != tt.status || msg != tt.msg {
			t.Errorf("%s: %d %s\nwant %d %s", tt.name, status, msg, tt.status, tt.msg)
		}
	}
}
