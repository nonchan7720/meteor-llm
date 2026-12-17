package proxy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

var (
	responsesStart = []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_a","object":"response","created_at":1,"status":"in_progress","model":"gpt-4o","output":[]}}`,
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_a","object":"response","created_at":1,"status":"in_progress","model":"gpt-4o","output":[]}}`,
	}
	responsesText = []string{
		`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"type":"message","id":"msg_a","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_a","part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":4,"output_index":0,"content_index":0,"item_id":"msg_a","delta":"Hello"}`,
	}
	responsesServerError = `{"type":"error","sequence_number":5,"code":"server_error","message":"boom","param":null}`
	// responsesBackup is a whole stream of the fallback
	responsesBackup = sseBody(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_b","object":"response","created_at":2,"status":"in_progress","model":"gpt-4o-mini","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_b","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_b","delta":" there"}`,
		`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_b","object":"response","created_at":2,"status":"completed","model":"gpt-4o-mini","output":[],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`,
	)
)

// events are the types and the data of the events of a stream.
func events(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for block := range strings.SplitSeq(strings.TrimSpace(stream), "\n\n") {
		for line := range strings.SplitSeq(block, "\n") {
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				var m map[string]any
				if err := json.Unmarshal([]byte(v), &m); err != nil {
					t.Fatalf("%v: %s", err, v)
				}
				out = append(out, m)
			}
		}
	}
	return out
}

// A stream that fails before output while a fallback can take over is held back: the client gets
// the fallback's stream alone, as if the first deployment had refused the call.
func TestMidStreamBeforeOutputFallsBack(t *testing.T) {
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(responsesStart, responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	if len(got) != 4 || got[0]["type"] != "response.created" || got[3]["type"] != "response.completed" {
		t.Fatalf("client stream %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "boom") {
		t.Errorf("the first stream's failure reached the client:\n%s", w.Body.String())
	}
	if h := w.Header(); h.Get("x-litellm-attempted-fallbacks") != "1" || h.Get("x-litellm-model-id") != "gpt-b-dep" {
		t.Errorf("headers %v", h)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 || len(e.rec.failures) != 0 {
		t.Errorf("logged %d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
	}
}

// A Responses stream cut after text goes on with a fallback asked to continue it: the client gets
// one stream, the fallback's events numbered on, and the cut is logged as its own failure.
func TestMidStreamContinuesAfterText(t *testing.T) {
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = replies(
		reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...)),
		reply(200, "text/event-stream", responsesBackup),
	)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0,"fallbacks":["gpt-b"]}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	var text strings.Builder
	for i, ev := range got {
		if ev["sequence_number"] != float64(i) {
			t.Errorf("event %d numbered %v", i, ev["sequence_number"])
		}
		if ev["type"] == "response.output_text.delta" {
			text.WriteString(ev["delta"].(string))
		}
		if ev["type"] == "error" {
			t.Errorf("the provider's failure reached the client: %v", ev)
		}
	}
	if text.String() != "Hello there" || got[len(got)-1]["type"] != "response.completed" {
		t.Fatalf("client stream %s", w.Body.String())
	}
	req, body := e.gw.last(t)
	if req.Deployment.ID != "gpt-b-dep" {
		t.Fatalf("continued on %s", req.Deployment.ID)
	}
	input, _ := body["input"].([]any)
	if len(input) != 3 {
		t.Fatalf("continuation input %v", body["input"])
	}
	assistant, _ := input[1].(map[string]any)
	instruction, _ := input[2].(map[string]any)
	if assistant["role"] != "assistant" || instruction["role"] != "user" ||
		!strings.Contains(instruction["content"].([]any)[0].(map[string]any)["text"].(string), `It ended with "Hello"`) {
		t.Errorf("continuation input %v", input)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	if p := e.rec.failures[0].Payload; p.ErrorInformation.ErrorClass != "MidStreamFallbackError" || p.ModelID != "gpt-dep" {
		t.Errorf("cut logged as %s on %s", p.ErrorInformation.ErrorClass, p.ModelID)
	}
	if p := e.rec.successes[0].Payload; p.ModelGroup != "gpt-b" || p.ModelParameters["fallbacks"] != nil {
		t.Errorf("continuation logged for %s with %v", p.ModelGroup, p.ModelParameters)
	}
}

// With nowhere to go, a Responses stream cut after text ends with the proxy's own failure event,
// numbered after the last, and the provider's code kept with it.
func TestMidStreamCutWithNoFallback(t *testing.T) {
	e := routedEnv(t, router.DefaultSettings())
	e.gw.reply = reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"hi","stream":true,"num_retries":0}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	last := got[len(got)-1]
	resp, _ := last["response"].(map[string]any)
	errObj, _ := resp["error"].(map[string]any)
	if last["type"] != "response.failed" || last["sequence_number"] != float64(5) || errObj["code"] != "server_error" ||
		errObj["provider_specific_fields"].(map[string]any)["code"] != "server_error" {
		t.Fatalf("last event %v", last)
	}
	if len(e.gw.reqs) != 1 {
		t.Errorf("upstream calls %d", len(e.gw.reqs))
	}
}

// A Messages stream's keepalive goes out at once while the frames are held (and the response's
// header with it); the retry that takes over a failure before content is invisible but for the ping.
func TestMidStreamMessagesPingLive(t *testing.T) {
	e := routedEnv(t, router.DefaultSettings())
	failing := sseBody(
		`{"type":"ping"}`,
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
	)
	e.gw.reply = replies(reply(200, "text/event-stream", failing), reply(200, "text/event-stream", anthropicStream))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}],"num_retries":1}`)
	if err != nil {
		t.Fatal(err)
	}
	got := events(t, w.Body.String())
	if got[0]["type"] != "ping" || got[1]["type"] != "message_start" || strings.Contains(w.Body.String(), "Overloaded") {
		t.Fatalf("client stream %s", w.Body.String())
	}
	if len(e.gw.reqs) != 2 {
		t.Errorf("upstream calls %d, want a retry", len(e.gw.reqs))
	}
	// the ping sent the header, before the retry
	if h := w.Header(); h.Get("x-litellm-attempted-retries") != "0" {
		t.Errorf("headers %v", h)
	}
}
