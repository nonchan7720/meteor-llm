package proxy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// failingAfter answers with a stream whose body fails with err after events.
func failingAfter(events string, err error) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	return func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		return &llm.UpstreamResponse{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(io.MultiReader(strings.NewReader(events), failReader{err})),
		}, nil
	}
}

type failReader struct{ err error }

func (r failReader) Read([]byte) (int, error) { return 0, r.err }

// lastEvent is the name and the data of the last event of a stream.
func lastEvent(t *testing.T, stream string) (string, map[string]any) {
	t.Helper()
	blocks := strings.Split(strings.TrimSpace(stream), "\n\n")
	var name string
	var data map[string]any
	for line := range strings.SplitSeq(blocks[len(blocks)-1], "\n") {
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			if err := json.Unmarshal([]byte(v), &data); err != nil {
				t.Fatalf("%v: %s", err, v)
			}
		}
	}
	return name, data
}

var (
	incomplete = &llm.ReadError{Kind: llm.ReadIncomplete, Err: io.ErrUnexpectedEOF}
	timedOut   = &llm.ReadError{Kind: llm.ReadTimeout, Timeout: time.Second, Err: context.DeadlineExceeded}
	cut        = incomplete.Error()
	stalled    = timedOut.Error()
)

var responsesHead = sseBody(
	`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":123,"status":"in_progress","model":"gpt-4o","output":[]}}`,
	`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`,
	`{"type":"response.content_part.added","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_1","part":{"type":"output_text","text":"","annotations":[]}}`,
	`{"type":"response.output_text.delta","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_1","delta":"hel"}`,
)

var anthropicHead = sseBody(
	`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"sec"}}`,
)

// TestStreamReadFailure: a provider's stream that fails once the client has part of it ends with an
// error event of the client's API, as LiteLLM's does, and the call is logged as a failure.
func TestStreamReadFailure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		ct     hook.CallType
		body   string
		events string
		err    error
		event  string
		check  func(t *testing.T, data map[string]any)
	}{
		{"responses cut", hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`, responsesHead, incomplete,
			"response.failed", responsesFailed(4, "server_error", cut)},
		{"responses timeout", hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`, responsesHead, timedOut,
			"response.failed", responsesFailed(4, "request_timeout", stalled)},
		{"messages cut", hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[]}`, anthropicHead, incomplete,
			"error", anthropicFailed(cut)},
		{"messages timeout", hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[]}`, anthropicHead, timedOut,
			"error", anthropicFailed(stalled)},
		{"messages on openai cut", hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"messages":[]}`, responsesHead, incomplete,
			"error", anthropicFailed(cut)},
		{"messages on openai timeout", hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"messages":[]}`, responsesHead, timedOut,
			"error", anthropicFailed(stalled)},
		{"responses on anthropic cut", hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"x"}`, anthropicHead, incomplete,
			"response.failed", bridgedFailed("server_error", cut)},
		{"responses on anthropic timeout", hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"x"}`, anthropicHead, timedOut,
			"response.failed", bridgedFailed("request_timeout", stalled)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.gw.reply = failingAfter(tt.events, tt.err)
			w, err := e.create(t, tt.ct, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			name, data := lastEvent(t, w.Body.String())
			if name != tt.event {
				t.Fatalf("last event %q:\n%s", name, w.Body.String())
			}
			tt.check(t, data)
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			// a broken connection is httpx's ReadError (ReadTimeout) to LiteLLM, which no provider raised
			class := map[error]string{incomplete: "ReadError", timedOut: "ReadTimeout"}[tt.err]
			if info := e.rec.failures[0].Payload.ErrorInformation; info.ErrorClass != class || info.ErrorCode != "" || info.Provider() != "" {
				t.Errorf("logged as %+v", info)
			}
		})
	}
}

func responsesFailed(seq float64, code, message string) func(*testing.T, map[string]any) {
	return func(t *testing.T, data map[string]any) {
		t.Helper()
		resp, _ := data["response"].(map[string]any)
		errObj, _ := resp["error"].(map[string]any)
		if data["sequence_number"] != seq || resp["id"] != llm.EncodeResponseID("openai", "gpt-dep", "resp_up") ||
			resp["created_at"] != float64(123) || resp["status"] != "failed" || resp["model"] != "gpt" ||
			errObj["code"] != code || errObj["message"] != message {
			t.Errorf("response.failed %v", data)
		}
	}
}

func bridgedFailed(code, message string) func(*testing.T, map[string]any) {
	return func(t *testing.T, data map[string]any) {
		t.Helper()
		resp, _ := data["response"].(map[string]any)
		errObj, _ := resp["error"].(map[string]any)
		if resp["status"] != "failed" || errObj["code"] != code || errObj["message"] != message {
			t.Errorf("response.failed %v", data)
		}
	}
}

func anthropicFailed(message string) func(*testing.T, map[string]any) {
	return func(t *testing.T, data map[string]any) {
		t.Helper()
		errObj, _ := data["error"].(map[string]any)
		if data["type"] != "error" || errObj["type"] != "api_error" || errObj["message"] != message {
			t.Errorf("error %v", data)
		}
	}
}

// TestStreamInBandFailure: a stream the provider ends with an error event of its own (the Messages
// API's error, the Responses API's response.failed or error) is logged as a failure, relayed or
// translated, with the status the event stands for.
func TestStreamInBandFailure(t *testing.T) {
	t.Parallel()
	anthropicOverloaded := anthropicHead + sseBody(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	responsesFailedEv := responsesHead + sseBody(`{"type":"response.failed","sequence_number":4,"response":{"id":"resp_up","object":"response","created_at":123,"status":"failed","model":"gpt-4o","output":[],"error":{"code":"server_error","message":"boom"}}}`)
	responsesError := responsesHead + sseBody(`{"type":"error","sequence_number":4,"code":"rate_limit_exceeded","message":"slow down","param":null}`)
	for _, tt := range []struct {
		name   string
		ct     hook.CallType
		body   string
		events string
		status string
	}{
		// relayed as it came, which LiteLLM logs as a success
		{"messages", hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[]}`, anthropicOverloaded, "529"},
		// LiteLLM logs the provider's own error, with its code
		{"responses failed", hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`, responsesFailedEv, "server_error"},
		{"responses error", hook.CallTypeResponses, `{"model":"gpt","stream":true,"input":"x"}`, responsesError, "429"},
		{"responses on anthropic", hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"x"}`, anthropicOverloaded, "500"},
		{"messages on openai", hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"messages":[]}`, responsesFailedEv, "500"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.gw.reply = reply(200, "text/event-stream", tt.events)
			if _, err := e.create(t, tt.ct, tt.body); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 0 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			if got := e.rec.failures[0].Payload.ErrorInformation.ErrorCode; got != tt.status {
				t.Errorf("error code %q, want %q", got, tt.status)
			}
		})
	}
}
