package apiformat_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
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

// An object where the API wants a list is read as a list of that object, as the translations to other APIs read it.
func TestObjectInPlaceOfAList(t *testing.T) {
	t.Parallel()
	file := `{"type":"input_file","file_id":"f"}`
	for _, tc := range []struct {
		name        string
		callType    hook.CallType
		body, want  string
		attachments int
	}{
		{"input", hook.CallTypeResponses, `{"input":{"role":"user","content":"%"}}`, "SECRET", 0},
		{"content", hook.CallTypeResponses, `{"input":[{"role":"user","content":{"type":"input_text","text":"%"}}]}`, "SECRET", 0},
		{"tool output", hook.CallTypeResponses, `{"input":{"type":"function_call_output","call_id":"c","output":{"type":"input_text","text":"%"}}}`, "SECRET", 0},
		{"file", hook.CallTypeResponses, `{"input":{"role":"user","content":` + file + `}}`, "", 1},
		{"system", hook.CallTypeAnthropicMessages, `{"system":{"type":"text","text":"%"}}`, "SECRET", 0},
		{"messages", hook.CallTypeAnthropicMessages, `{"messages":{"role":"user","content":{"type":"text","text":"%"}}}`, "SECRET", 0},
		{"chat messages", hook.CallTypeCompletion, `{"messages":{"role":"user","content":{"type":"text","text":"%"}}}`, "SECRET", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := decode(t, strings.ReplaceAll(tc.body, "%", "secret"))
			slots, _ := apiformat.RequestSlots(tc.callType, body)
			upper(slots)
			if got, want := canonical(t, body), canonical(t, decode(t, strings.ReplaceAll(tc.body, "%", tc.want))); got != want {
				t.Errorf("masked %s, want %s", got, want)
			}
			if got := apiformat.RequestAttachments(tc.callType, body); len(got) != tc.attachments {
				t.Errorf("attachments %q", got)
			}
		})
	}
}

func TestUnknownCallType(t *testing.T) {
	t.Parallel()
	slots, images := apiformat.RequestSlots(hook.CallTypeGetResponses, map[string]any{"input": "x"})
	if len(slots) != 0 || len(images) != 0 {
		t.Fatalf("slots = %v images = %v", slots, images)
	}
}

// attached writes attachments as "label", "label=image data URL" or "label:text".
func attached(attachments []guardrail.Attachment) string {
	out := make([]string, len(attachments))
	for i, a := range attachments {
		switch out[i] = a.Label; {
		case a.Image != "":
			out[i] += "=" + a.Image
		case a.Text != "":
			out[i] += ":" + a.Text
		}
	}
	return strings.Join(out, "|")
}

// Content no guardrail can read as text or an inline image is named, so that a guardrail can refuse
// it rather than let it through unchecked; images and documents inside tool results and documents are
// checked too.
func TestAnthropicAttachments(t *testing.T) {
	t.Parallel()
	body := decode(t, `{
	  "messages": [
	    {"role": "user", "content": [
	      {"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBE"}, "title": "pdf title"},
	      {"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "doc text"}, "title": "t", "context": "c"},
	      {"type": "document", "source": {"type": "content", "content": [
	        {"type": "text", "text": "doc part"},
	        {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "AAA"}}
	      ]}},
	      {"type": "document", "source": {"type": "content", "content": "doc string"}},
	      {"type": "image", "source": {"type": "file", "file_id": "file_1"}},
	      {"type": "container_upload", "file_id": "file_2"},
	      {"type": "tool_result", "tool_use_id": "t1", "content": [
	        {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "BBB"}},
	        {"type": "document", "source": {"type": "text", "data": "tool doc"}}
	      ]}
	    ]}
	  ]
	}`)
	slots, _ := apiformat.RequestSlots(hook.CallTypeAnthropicMessages, body)
	if got := strings.Join(texts(slots), "|"); got != "" {
		t.Errorf("texts = %s", got)
	}
	want := "document:pdf title|document|document:t\nc\ndoc text|document:doc part|image=data:image/png;base64,AAA|document:doc string|" +
		"image (url or file source)|container_upload|image=data:image/png;base64,BBB|document:tool doc"
	if got := attached(apiformat.RequestAttachments(hook.CallTypeAnthropicMessages, body)); got != want {
		t.Errorf("attachments =\n%s\nwant\n%s", got, want)
	}
}

// Documents in documents are read three deep; what is deeper is refused.
func TestNestedDocuments(t *testing.T) {
	t.Parallel()
	block := `{"type": "text", "text": "deep"}`
	var got []string
	for range 4 {
		block = `{"type": "document", "source": {"type": "content", "content": [` + block + `]}}`
		body := decode(t, `{"messages": [{"role": "user", "content": [`+block+`]}]}`)
		got = append(got, attached(apiformat.RequestAttachments(hook.CallTypeAnthropicMessages, body)))
	}
	if want := "document:deep,document:deep,document:deep,document (nested too deep)"; strings.Join(got, ",") != want {
		t.Errorf("attachments = %q, want %s", got, want)
	}
}

// Any block with a text is read, whatever its type, and the results of MCP tools as those of tools.
func TestTextOfAnyBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		callType hook.CallType
		body     string
		want     string
	}{
		{hook.CallTypeAnthropicMessages, `{"messages": [{"role": "user", "content": [
		  {"type": "input_text", "text": "a"},
		  {"type": "mcp_tool_result", "content": [{"type": "text", "text": "b"}]},
		  {"type": "tool_result", "content": [{"type": "other", "text": "c"}]}]}]}`, "a|b|c"},
		{hook.CallTypeCompletion, `{"messages": [{"role": "user", "content": [{"type": "input_text", "text": "a"}]}]}`, "a"},
		{hook.CallTypeResponses, `{"input": [
		  {"type": "compaction", "encrypted_content": "{\"type\":\"compaction\",\"content\":\"so far\"}"},
		  {"type": "function_call_output", "call_id": "c", "output": {"k": "v"}},
		  {"type": "tool_result", "call_id": "c", "output": "r"},
		  {"type": "function_call_output", "call_id": "c", "output": [{"type": "input_file", "file_id": "f"}]}]}`, `so far|{"k": "v"}|r`},
	} {
		body := decode(t, tc.body)
		slots, _ := apiformat.RequestSlots(tc.callType, body)
		if got := strings.Join(texts(slots), "|"); got != tc.want {
			t.Errorf("%s: texts = %s, want %s", tc.callType, got, tc.want)
		}
		upper(slots)
		slots, _ = apiformat.RequestSlots(tc.callType, body)
		if got := strings.Join(texts(slots), "|"); got != strings.ToUpper(tc.want) {
			t.Errorf("%s: written back: %s", tc.callType, got)
		}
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
	    {"type": "function_call_output", "call_id": "c1", "output": [{"type": "input_image", "image_url": "data:image/png;base64,CCC"}]},
	    {"type": "computer_call_output", "call_id": "c2", "output": {"type": "computer_screenshot", "image_url": "https://x/s.png"}}
	  ]
	}`)
	slots, images := apiformat.RequestSlots(hook.CallTypeResponses, body)
	if got := strings.Join(texts(slots), "|"); got != "look" {
		t.Errorf("texts = %s", got)
	}
	if strings.Join(images, "|") != "data:image/png;base64,CCC" {
		t.Errorf("images = %v", images)
	}
	want := "input_file|input_audio|input_image (remote URL or file id)|input_image=data:image/png;base64,CCC|computer_screenshot (remote URL or file id)"
	if got := attached(apiformat.RequestAttachments(hook.CallTypeResponses, body)); got != want {
		t.Errorf("attachments = %s", got)
	}
	if got := apiformat.RequestAttachments(hook.CallTypeResponses, decode(t, `{"input": "hi"}`)); len(got) != 0 {
		t.Errorf("attachments of a string input = %v", got)
	}
}
