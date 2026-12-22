package apiformat_test

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

func blockErr() *hook.ModifyResponseError {
	return &hook.ModifyResponseError{
		Message: "blocked by policy", Model: "m", GuardrailName: "g",
		OriginalResponse: map[string]any{"usage": map[string]any{"input_tokens": float64(5), "output_tokens": float64(2)}},
	}
}

func TestBlockResponseAnthropic(t *testing.T) {
	t.Parallel()
	got := apiformat.BlockResponse(hook.CallTypeAnthropicMessages, blockErr())
	id, _ := got["id"].(string)
	if !strings.HasPrefix(id, "msg_") {
		t.Errorf("id = %q", id)
	}
	delete(got, "id")
	b, _ := json.Marshal(got)
	want := `{"content":[{"text":"blocked by policy","type":"text"}],"model":"m","role":"assistant","stop_reason":"end_turn","stop_sequence":null,"type":"message","usage":{"input_tokens":5,"output_tokens":2}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestBlockResponseResponses(t *testing.T) {
	t.Parallel()
	got := apiformat.BlockResponse(hook.CallTypeResponses, &hook.ModifyResponseError{Message: "no", Model: "m"})
	if !strings.HasPrefix(got["id"].(string), "resp_") || got["object"] != "response" || got["status"] != "completed" {
		t.Errorf("envelope: %v", got)
	}
	slots := apiformat.ResponseSlots(hook.CallTypeResponses, got)
	if len(slots) != 1 || slots[0].Text != "no" {
		t.Errorf("output texts: %+v", slots)
	}
	usage := got["usage"].(map[string]any)
	if usage["input_tokens"] != 0 || usage["output_tokens"] != 0 || usage["total_tokens"] != 0 {
		t.Errorf("usage of a pre-call block: %v", usage)
	}
}

// A block stream, assembled again, is the block response.
func TestBlockStreamRoundTrip(t *testing.T) {
	t.Parallel()
	for _, ct := range []hook.CallType{hook.CallTypeResponses, hook.CallTypeAnthropicMessages} {
		t.Run(string(ct), func(t *testing.T) {
			resp := apiformat.BlockResponse(ct, blockErr())
			stream := apiformat.BlockStream(ct, resp, true)
			r := sse.NewReader(strings.NewReader(string(stream)))
			a := apiformat.NewStreamAssembler(ct)
			n := 0
			for {
				ev, err := r.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				var data map[string]any
				if err := json.Unmarshal([]byte(ev.Data), &data); err != nil {
					t.Fatalf("event %d: %v", n, err)
				}
				if data["type"] != ev.Name {
					t.Errorf("event name %q, type %v", ev.Name, data["type"])
				}
				a.Add([]byte(ev.Data))
				n++
			}
			got, _ := json.Marshal(a.Response())
			want, _ := json.Marshal(resp)
			if string(got) != string(want) {
				t.Errorf("assembled %s\nwant      %s", got, want)
			}
		})
	}
}

// A chat block that replaces a stream is one chunk with the usage of the stream; one of a call that
// got no stream has its finish reason in a chunk of its own.
func TestChatBlock(t *testing.T) {
	t.Parallel()
	e := &hook.ModifyResponseError{Message: "no", Model: "m", OriginalResponse: map[string]any{"usage": map[string]any{
		"prompt_tokens": 5.0, "completion_tokens": 7.0, "total_tokens": 12.0, "completion_tokens_details": map[string]any{"reasoning_tokens": 2.0, "audio_tokens": nil},
	}}}
	resp := apiformat.BlockResponse(hook.CallTypeCompletion, e)
	resp["id"], resp["created"] = "c", 1
	head := `data: {"choices":[{"delta":{"content":"no","role":"assistant"},"finish_reason":`
	tail := `,"index":0}],"created":1,"id":"c","model":"m","object":"chat.completion.chunk"`
	for replaces, want := range map[bool]string{
		true: head + `"content_filter"` + tail + `,"usage":{"completion_tokens":7,"completion_tokens_details":{"reasoning_tokens":2},"prompt_tokens":5,"total_tokens":12}}` + "\n\n",
		false: head + `null` + tail + "}\n\n" +
			`data: {"choices":[{"delta":{},"finish_reason":"content_filter"` + tail + "}\n\n",
	} {
		if got := string(apiformat.BlockStream(hook.CallTypeCompletion, resp, replaces)); got != want+"data: [DONE]\n\n" {
			t.Errorf("replaces %v: %s\nwant %s", replaces, got, want)
		}
	}
	answer := apiformat.BlockAnswer(hook.CallTypeCompletion, resp)
	usage, _ := answer["usage"].(map[string]any)
	if v, ok := usage["prompt_tokens_details"]; !ok || v != nil {
		t.Errorf("answer usage %v", usage)
	}
}
