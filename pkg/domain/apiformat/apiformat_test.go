package apiformat_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func texts(slots []apiformat.Slot) []string {
	out := make([]string, len(slots))
	for i, s := range slots {
		out[i] = s.Text
	}
	return out
}

// upper rewrites every slot to upper case, so the test sees where each one is written back.
func upper(slots []apiformat.Slot) {
	for _, s := range slots {
		s.Set(strings.ToUpper(s.Text))
	}
}

func canonical(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_ = json.Compact(&out, b)
	return out.String()
}

func TestResponsesRequest(t *testing.T) {
	t.Parallel()
	body := decode(t, `{
	  "model": "gpt-4o",
	  "instructions": "be nice",
	  "input": [
	    {"role": "user", "content": "hi"},
	    {"role": "user", "content": [
	      {"type": "input_text", "text": "look"},
	      {"type": "input_image", "image_url": "https://example.com/a.png"}
	    ]},
	    {"role": "assistant", "content": [{"type": "output_text", "text": "ok"}, {"type": "refusal", "refusal": "no"}]},
	    {"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
	    {"type": "function_call_output", "call_id": "c1", "output": "result"}
	  ]
	}`)
	slots, images := apiformat.RequestSlots(hook.CallTypeResponses, body)
	if got := strings.Join(texts(slots), "|"); got != "be nice|hi|look|ok|no|result" {
		t.Fatalf("texts = %s", got)
	}
	if len(images) != 1 || images[0] != "https://example.com/a.png" {
		t.Fatalf("images = %v", images)
	}
	upper(slots)
	want := `{"input":[{"content":"HI","role":"user"},{"content":[{"text":"LOOK","type":"input_text"},{"image_url":"https://example.com/a.png","type":"input_image"}],"role":"user"},` +
		`{"content":[{"text":"OK","type":"output_text"},{"refusal":"NO","type":"refusal"}],"role":"assistant"},{"arguments":"{}","call_id":"c1","name":"f","type":"function_call"},` +
		`{"call_id":"c1","output":"RESULT","type":"function_call_output"}],"instructions":"BE NICE","model":"gpt-4o"}`
	if got := canonical(t, body); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestResponsesRequestStringInput(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"model": "gpt-4o", "input": "hello"}`)
	slots, _ := apiformat.RequestSlots(hook.CallTypeResponses, body)
	upper(slots)
	if body["input"] != "HELLO" {
		t.Fatalf("input = %v", body["input"])
	}
}

// The instructions of a compaction edit are a prompt: every API's guardrails read and mask them.
func TestCompactionInstructions(t *testing.T) {
	t.Parallel()
	for _, cm := range []string{
		`{"edits": [{"type": "clear_tool_uses_20250919"}, {"type": "compact_20260112", "instructions": "sum up"}]}`,
		`[{"type": "compaction", "instructions": "sum up"}]`,
	} {
		for _, api := range []hook.CallType{hook.CallTypeResponses, hook.CallTypeCompletion, hook.CallTypeAnthropicMessages} {
			said := `"messages": [{"role": "user", "content": "hi"}]`
			if api == hook.CallTypeResponses {
				said = `"input": "hi"`
			}
			body := decode(t, `{`+said+`, "context_management": `+cm+`}`)
			slots, _ := apiformat.RequestSlots(api, body)
			if got := strings.Join(texts(slots), "|"); got != "sum up|hi" {
				t.Errorf("%s: texts = %s", api, got)
			}
			upper(slots)
			if sent, _ := json.Marshal(body["context_management"]); !strings.Contains(string(sent), "SUM UP") {
				t.Errorf("%s: context_management = %s", api, sent)
			}
		}
	}
}

func TestResponsesResponse(t *testing.T) {
	t.Parallel()
	resp := decode(t, `{"id": "resp_1", "output": [
	  {"type": "reasoning", "summary": []},
	  {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "answer", "annotations": []}, {"type": "output_text", "text": ""}]},
	  {"type": "function_call", "name": "f", "arguments": "{}"}
	]}`)
	slots := apiformat.ResponseSlots(hook.CallTypeResponses, resp)
	if got := strings.Join(texts(slots), "|"); got != "answer" {
		t.Fatalf("texts = %q", got)
	}
	upper(slots)
	content := resp["output"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if content["text"] != "ANSWER" {
		t.Fatalf("text = %v", content["text"])
	}
}

func TestAnthropicRequest(t *testing.T) {
	t.Parallel()
	body := decode(t, `{
	  "model": "claude",
	  "system": [{"type": "text", "text": "sys"}],
	  "messages": [
	    {"role": "user", "content": "hi"},
	    {"role": "assistant", "content": [{"type": "text", "text": "ok"}, {"type": "tool_use", "id": "t1", "name": "f", "input": {}}]},
	    {"role": "user", "content": [
	      {"type": "tool_result", "tool_use_id": "t1", "content": "out"},
	      {"type": "tool_result", "tool_use_id": "t2", "content": [{"type": "text", "text": "out2"}]},
	      {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "AAA"}},
	      {"type": "text", "text": "more"}
	    ]}
	  ]
	}`)
	slots, images := apiformat.RequestSlots(hook.CallTypeAnthropicMessages, body)
	if got := strings.Join(texts(slots), "|"); got != "sys|hi|ok|out|out2|more" {
		t.Fatalf("texts = %s", got)
	}
	if len(images) != 1 || images[0] != "data:image/png;base64,AAA" {
		t.Fatalf("images = %v", images)
	}
	upper(slots)
	want := `{"messages":[{"content":"HI","role":"user"},{"content":[{"text":"OK","type":"text"},{"id":"t1","input":{},"name":"f","type":"tool_use"}],"role":"assistant"},` +
		`{"content":[{"content":"OUT","tool_use_id":"t1","type":"tool_result"},{"content":[{"text":"OUT2","type":"text"}],"tool_use_id":"t2","type":"tool_result"},` +
		`{"source":{"data":"AAA","media_type":"image/png","type":"base64"},"type":"image"},{"text":"MORE","type":"text"}],"role":"user"}],"model":"claude","system":[{"text":"SYS","type":"text"}]}`
	if got := canonical(t, body); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestAnthropicSystemString(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"system": "sys", "messages": []}`)
	slots, _ := apiformat.RequestSlots(hook.CallTypeAnthropicMessages, body)
	upper(slots)
	if body["system"] != "SYS" {
		t.Fatalf("system = %v", body["system"])
	}
}

func TestAnthropicResponse(t *testing.T) {
	t.Parallel()
	resp := decode(t, `{"type": "message", "content": [{"type": "thinking", "thinking": "hmm"}, {"type": "text", "text": "answer"}, {"type": "tool_use", "name": "f", "input": {}}]}`)
	slots := apiformat.ResponseSlots(hook.CallTypeAnthropicMessages, resp)
	if got := strings.Join(texts(slots), "|"); got != "answer" {
		t.Fatalf("texts = %q", got)
	}
}

func TestUnknownCallType(t *testing.T) {
	t.Parallel()
	slots, images := apiformat.RequestSlots(hook.CallTypeGetResponses, map[string]any{"input": "x"})
	if len(slots) != 0 || len(images) != 0 {
		t.Fatalf("slots = %v images = %v", slots, images)
	}
}

// Content no guardrail can read as text or an inline image is named, so that a guardrail can refuse
// it rather than let it through unchecked; images and document texts inside tool results and
// documents are checked too.
func TestAnthropicAttachments(t *testing.T) {
	t.Parallel()
	body := decode(t, `{
	  "messages": [
	    {"role": "user", "content": [
	      {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBE"}},
	      {"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "doc text"}},
	      {"type": "document", "source": {"type": "content", "content": [{"type": "text", "text": "doc part"}]}},
	      {"type": "image", "source": {"type": "file", "file_id": "file_1"}},
	      {"type": "container_upload", "file_id": "file_2"},
	      {"type": "tool_result", "tool_use_id": "t1", "content": [{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "BBB"}}]}
	    ]}
	  ]
	}`)
	slots, images := apiformat.RequestSlots(hook.CallTypeAnthropicMessages, body)
	if got := strings.Join(texts(slots), "|"); got != "doc text|doc part" {
		t.Errorf("texts = %s", got)
	}
	if strings.Join(images, "|") != "data:image/png;base64,BBB" {
		t.Errorf("images = %v", images)
	}
	if got := strings.Join(apiformat.RequestAttachments(hook.CallTypeAnthropicMessages, body), "|"); got != "document|image (file)|container_upload" {
		t.Errorf("attachments = %s", got)
	}
	upper(slots)
	if got := canonical(t, body); !strings.Contains(got, `"data":"DOC TEXT"`) || !strings.Contains(got, `"text":"DOC PART"`) {
		t.Errorf("masked document texts not written back: %s", got)
	}
}

func TestResponsesAttachments(t *testing.T) {
	t.Parallel()
	body := decode(t, `{
	  "input": [
	    {"role": "user", "content": [
	      {"type": "input_text", "text": "look"},
	      {"type": "input_file", "file_id": "file_1"},
	      {"type": "input_audio", "input_audio": {"data": "AAA", "format": "wav"}},
	      {"type": "input_image", "file_id": "file_2"}
	    ]},
	    {"type": "function_call_output", "call_id": "c1", "output": [{"type": "input_image", "image_url": "data:image/png;base64,CCC"}]}
	  ]
	}`)
	slots, images := apiformat.RequestSlots(hook.CallTypeResponses, body)
	if got := strings.Join(texts(slots), "|"); got != "look" {
		t.Errorf("texts = %s", got)
	}
	if strings.Join(images, "|") != "data:image/png;base64,CCC" {
		t.Errorf("images = %v", images)
	}
	if got := strings.Join(apiformat.RequestAttachments(hook.CallTypeResponses, body), "|"); got != "input_file|input_audio|input_image (file)" {
		t.Errorf("attachments = %s", got)
	}
	if got := apiformat.RequestAttachments(hook.CallTypeResponses, decode(t, `{"input": "hi"}`)); len(got) != 0 {
		t.Errorf("attachments of a string input = %v", got)
	}
}

// A `system` in a request of an API without that field, which a translated call passes on to its provider, is
// read and written back too.
func TestPassedOnSystem(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		call              hook.CallType
		body, texts, want string
	}{
		{hook.CallTypeResponses, `{"instructions":"i","system":"s","input":"hi"}`, "i|s|hi", `{"input":"HI","instructions":"I","system":"S"}`},
		{hook.CallTypeResponses, `{"system":[{"type":"text","text":"s"},{"text":"t"},"x"],"input":[]}`, "s|t",
			`{"input":[],"system":[{"text":"S","type":"text"},{"text":"T"},"x"]}`},
		{hook.CallTypeCompletion, `{"system":"s","messages":[{"role":"user","content":"hi"}]}`, "s|hi",
			`{"messages":[{"content":"HI","role":"user"}],"system":"S"}`},
	} {
		body := decode(t, tt.body)
		slots, _ := apiformat.RequestSlots(tt.call, body)
		if got := strings.Join(texts(slots), "|"); got != tt.texts {
			t.Errorf("%s: texts %q, want %q", tt.body, got, tt.texts)
		}
		upper(slots)
		if got := canonical(t, body); got != tt.want {
			t.Errorf("%s: body\n%s\nwant\n%s", tt.body, got, tt.want)
		}
	}
}
