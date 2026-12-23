package proxy_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

var responsesDone = sseBody(
	`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_up","object":"response","created_at":123,"status":"completed","model":"gpt-4o","output":[]}}`)

// TestResponsesStreamEnd: a provider's Responses stream is whole once its terminal event came, and
// failed without one, whichever API the client called.
func TestResponsesStreamEnd(t *testing.T) {
	t.Parallel()
	const early = "openai closed the responses stream before any terminal event"
	dropped := &llm.ReadError{Kind: llm.ReadIncomplete}
	for _, tt := range []struct {
		name, events string
		err          error
		// class is the logged failure's, "" for a success; failure what the client is told
		class, failure string
		calls          int
	}{
		{"closed early", responsesHead, nil, "APIConnectionError", early, 1},
		{"closed at once", "", nil, "APIConnectionError", early, 3},
		{"done early", responsesHead + "data: [DONE]\n\n" + responsesDone, nil, "APIConnectionError", early, 1},
		{"dropped at the end", responsesHead + responsesDone, dropped, "", "", 1},
		{"unreadable events", "data: {no\n\n" + responsesHead + "data: [1]\n\ndata: null\n\n" + responsesDone + "data: [DONE]\n\n", nil, "", "", 1},
		{"untyped error", responsesHead + `data: {"error":{"message":"boom"}}` + "\n\n", nil, "MidStreamFallbackError", "boom", 1},
		{"untyped error at once", `data: {"error":"odd"}` + "\n\n", nil, "MidStreamFallbackError", "Response API in-stream error", 3},
	} {
		for ct, body := range map[hook.CallType]string{
			hook.CallTypeResponses:         `{"model":"gpt","input":"hi","stream":true}`,
			hook.CallTypeAnthropicMessages: `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
		} {
			e := newEnv(t)
			e.gw.reply = reply(200, "text/event-stream", tt.events)
			if tt.err != nil {
				e.gw.reply = failingAfter(tt.events, tt.err)
			}
			w, err := e.create(t, ct, body)
			if err != nil {
				t.Fatalf("%s %s: %v", tt.name, ct, err)
			}
			e.flush(t)
			out := w.Body.String()
			failed := strings.Contains(out, "event: response.failed") || strings.Contains(out, "event: error")
			if failed != (tt.class != "") || !strings.Contains(out, tt.failure) || strings.Contains(out, "data: [") || len(e.gw.reqs) != tt.calls {
				t.Errorf("%s %s: %d calls, answered\n%s", tt.name, ct, len(e.gw.reqs), out)
			}
			if tt.class == "" {
				if len(e.rec.failures) != 0 || len(e.rec.successes) != 1 {
					t.Errorf("%s %s: logged %d failures", tt.name, ct, len(e.rec.failures))
				}
				continue
			}
			// the attempts of a call log one failure
			if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ErrorInformation.ErrorClass != tt.class {
				t.Errorf("%s %s: logged %d failures, %+v", tt.name, ct, len(e.rec.failures), e.rec.failures[0].Payload.ErrorInformation)
			}
		}
	}
}

// TestResponsesStreamUsage: a response that ended without usage has LiteLLM's estimate of it.
func TestResponsesStreamUsage(t *testing.T) {
	t.Parallel()
	usage := regexp.MustCompile(`"input_tokens":[1-9]\d*,"output_tokens":3\b`)
	for ct, body := range map[hook.CallType]string{
		hook.CallTypeResponses:         `{"model":"gpt","input":"hi","stream":true}`,
		hook.CallTypeAnthropicMessages: `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"stream":true}`,
	} {
		e := countedEnv(t)
		e.gw.reply = reply(200, "text/event-stream", responsesHead+responsesDone)
		w, err := e.create(t, ct, body)
		if err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if !usage.MatchString(w.Body.String()) {
			t.Errorf("%s: no estimate in\n%s", ct, w.Body.String())
		}
		p := e.rec.successes[0].Payload
		if p.PromptTokens == 0 || p.CompletionTokens != len("hel") || p.Metadata.UsageObject["prompt_tokens_details"] != nil {
			t.Errorf("%s: logged %v", ct, p.Metadata.UsageObject)
		}
	}
}

// TestLifecycleOfTheFallenBackFrom: a Responses stream whose fallback failed with nothing sent begins
// with the events of the stream it fell back from.
func TestLifecycleOfTheFallenBackFrom(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	created := sseBody(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":123,"status":"in_progress","model":"gpt-4o","output":[]}}`)
	n := 0
	e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
		n++
		if n == 1 {
			return failingAfter(created, &llm.ReadError{Kind: llm.ReadIncomplete})(ctx, req)
		}
		return failingAfter("", &llm.ReadError{Kind: llm.ReadIncomplete})(ctx, req)
	}
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["claude"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if out := w.Body.String(); n != 2 || !strings.HasPrefix(out, "event: response.created") || !strings.Contains(out, `"sequence_number":1`) {
		t.Errorf("%d calls, answered\n%s", n, out)
	}
}
