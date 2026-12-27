package midstream_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProgressResponses(t *testing.T) {
	t.Parallel()
	var p midstream.Progress
	steps := []struct {
		event  string
		output bool
	}{
		{`{"type":"response.created","response":{"id":"r"}}`, false},
		{`{"type":"response.in_progress"}`, false},
		{`{"type":"response.output_item.added","item":{"type":"message"}}`, true},
		{`{"type":"response.output_text.delta","delta":"Hel"}`, true},
		{`{"type":"response.output_text.delta","delta":"lo"}`, true},
	}
	for i, s := range steps {
		p.See(hook.CallTypeResponses, []byte(s.event))
		if p.Output() != s.output {
			t.Fatalf("after event %d: output %v, want %v", i, p.Output(), s.output)
		}
	}
	if p.Text() != "Hello" || p.ToolCall() {
		t.Fatalf("text %q tool call %v", p.Text(), p.ToolCall())
	}
}

func TestProgressToolCall(t *testing.T) {
	t.Parallel()
	for _, ev := range []string{
		`{"type":"response.output_item.added","item":{"type":"function_call"}}`,
		`{"type":"response.output_item.done","item":{"type":"custom_tool_call"}}`,
		`{"type":"response.function_call_arguments.delta","delta":"{"}`,
		`{"type":"response.custom_tool_call_input.delta","delta":"x"}`,
	} {
		var p midstream.Progress
		p.See(hook.CallTypeResponses, []byte(ev))
		if !p.ToolCall() {
			t.Errorf("%s: no tool call", ev)
		}
	}
	// a server-side tool is not the client's tool call
	var p midstream.Progress
	p.See(hook.CallTypeResponses, []byte(`{"type":"response.output_item.added","item":{"type":"web_search_call"}}`))
	if p.ToolCall() {
		t.Error("web_search_call counted as a tool call")
	}
}

// Generated is what the stream generated, text and tool input alike, on either API.
func TestProgressGenerated(t *testing.T) {
	t.Parallel()
	var r midstream.Progress
	for _, ev := range []string{
		`{"type":"response.output_text.delta","delta":"Hi "}`,
		`{"type":"response.function_call_arguments.delta","delta":"{\"city\":"}`,
		`{"type":"response.custom_tool_call_input.delta","delta":"x"}`,
	} {
		r.See(hook.CallTypeResponses, []byte(ev))
	}
	if r.Generated() != `Hi {"city":x` || r.Text() != "Hi " {
		t.Errorf("responses: generated %q, text %q", r.Generated(), r.Text())
	}
	var m midstream.Progress
	for _, ev := range []string{
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\""}}`,
	} {
		m.See(hook.CallTypeAnthropicMessages, []byte(ev))
	}
	if m.Generated() != `Hello{"a"` {
		t.Errorf("messages: generated %q", m.Generated())
	}
}

func TestProgressMessages(t *testing.T) {
	t.Parallel()
	var p midstream.Progress
	for _, ev := range []string{
		`{"type":"message_start","message":{}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use"}}`,
		`{"type":"ping"}`,
	} {
		p.See(hook.CallTypeAnthropicMessages, []byte(ev))
		if p.Output() {
			t.Fatalf("%s: output before content", ev)
		}
	}
	p.See(hook.CallTypeAnthropicMessages, []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`))
	if !p.Output() {
		t.Fatal("content_block_delta is no output")
	}
}

func TestProgressHeldTooLong(t *testing.T) {
	t.Parallel()
	var p midstream.Progress
	for range midstream.MaxHeld {
		if p.Output() {
			t.Fatal("output too early")
		}
		p.See(hook.CallTypeResponses, []byte(`{"type":"response.in_progress"}`))
	}
	if !p.Output() {
		t.Fatalf("%d events held, still no output", midstream.MaxHeld)
	}
}

const instruction = "The previous assistant response was interrupted mid-stream. It ended with %s. Continue exactly where it stopped, " +
	"so your first characters are the ones that would have come right after it, and do not repeat any of its content. %s " +
	"Your response must read as a seamless continuation."

const (
	noSpace = "It ends without trailing whitespace, so begin with a space if your first word starts a new word."
	space   = "It already ends with whitespace, so do not add another space before your first word."
)

func instructionFor(ending, seam string) string {
	return strings.Replace(strings.Replace(instruction, "%s", ending, 1), "%s", seam, 1)
}

func words(s string) int { return len(strings.Fields(s)) }

func TestContinue(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"model":"m","input":[{"role":"user","content":"Say hello"}],"stream":true,"max_output_tokens":100,"extra_body":{"max_tokens":50}}`)
	c := midstream.NewContinuation(body)
	got, ok := c.Next(body, "Hello there", words)
	if !ok {
		t.Fatal("not continued")
	}
	want := decode(t, `{"model":"m","stream":true,"max_output_tokens":98,"extra_body":{"max_tokens":48},"input":[
		{"role":"user","content":"Say hello"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello there"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":`+quote(instructionFor(`"Hello there"`, noSpace))+`}]}]}`)
	if diff := different(want, got); diff != "" {
		t.Fatalf("(-want +got)\n%s", diff)
	}
	if body["max_output_tokens"] != json.Number("100") {
		t.Fatal("the request was changed")
	}
	// cut again: the text so far goes on, and the limits shrink by the new text only
	again, ok := c.Next(got, "Hello there friend ", words)
	if !ok {
		t.Fatal("not continued again")
	}
	if again["max_output_tokens"] != json.Number("97") {
		t.Fatalf("max_output_tokens %v", again["max_output_tokens"])
	}
	items := again["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("input %v", items)
	}
	last := items[2].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if last != instructionFor(`"Hello there friend "`, space) {
		t.Fatalf("instruction %q", last)
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestContinueStringInput(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"input":"Say hello","instructions":"Be brief"}`)
	got, ok := midstream.NewContinuation(body).Next(body, "Hi", words)
	if !ok {
		t.Fatal("not continued")
	}
	first := got["input"].([]any)[0]
	want := map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Say hello"}}}
	if diff := different(want, first); diff != "" {
		t.Fatal(diff)
	}
	if got["instructions"] != "Be brief" {
		t.Fatal("instructions dropped")
	}
}

func TestContinueEnding(t *testing.T) {
	t.Parallel()
	// the last 100 characters, quoted as Python's json.dumps(ensure_ascii=False) does
	text := strings.Repeat("あ", 120) + "\"\n\u2028"
	body := decode(t, `{"input":"x"}`)
	got, _ := midstream.NewContinuation(body).Next(body, text, words)
	items := got["input"].([]any)
	instr := items[2].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	ending := `"` + strings.Repeat("あ", 97) + `\"\n` + "\u2028" + `"`
	if instr != instructionFor(ending, space) {
		t.Fatalf("instruction %q", instr)
	}
	if utf8.RuneCountInString(text) <= 100 {
		t.Fatal("bad fixture")
	}
}

func TestContinueRefused(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"spent":               `{"input":"x","max_output_tokens":2}`,
		"spent-in-extra-body": `{"input":"x","extra_body":{"max_completion_tokens":1}}`,
		"json-schema":         `{"input":"x","text":{"format":{"type":"json_schema","schema":{}}}}`,
		"response-format":     `{"input":"x","response_format":{"type":"json_object"}}`,
		"text-format":         `{"input":"x","text_format":"X"}`,
		"tool-required":       `{"input":"x","tool_choice":"required"}`,
		"tool-named":          `{"input":"x","tool_choice":{"type":"function","name":"f"}}`,
		"n":                   `{"input":"x","n":2}`,
		"merge-reasoning":     `{"input":"x","merge_reasoning_content_in_choices":true}`,
		"in-extra-body":       `{"input":"x","extra_body":{"tool_choice":"required"}}`,
	} {
		b := decode(t, body)
		if _, ok := midstream.NewContinuation(b).Next(b, "two words", words); ok {
			t.Errorf("%s: continued", name)
		}
	}
	for name, body := range map[string]string{
		"text":          `{"input":"x","text":{"format":{"type":"text"}}}`,
		"allowed-tools": `{"input":"x","tool_choice":{"type":"allowed_tools","mode":"auto","tools":[]}}`,
		"auto":          `{"input":"x","tool_choice":"auto","n":1}`,
	} {
		b := decode(t, body)
		if _, ok := midstream.NewContinuation(b).Next(b, "two words", words); !ok {
			t.Errorf("%s: not continued", name)
		}
	}
}

func TestPrefilled(t *testing.T) {
	t.Parallel()
	body := decode(t, `{"input":"Say hello"}`)
	c := midstream.NewContinuation(body)
	next, _ := c.Next(body, "Hello", words)
	got := c.Prefilled(next)
	items := got["input"].([]any)
	if len(items) != 2 || items[1].(map[string]any)["role"] != "assistant" {
		t.Fatalf("input %v", items)
	}
	if len(next["input"].([]any)) != 3 {
		t.Fatal("the continuation was changed")
	}
	// a request that is no continuation is left as it is
	if diff := different(body, c.Prefilled(body)); diff != "" {
		t.Fatal(diff)
	}
}

func TestStitchSequence(t *testing.T) {
	t.Parallel()
	s := midstream.NewStitch()
	seq := func(data string) any {
		return decode(t, string(s.Event([]byte(data))))["sequence_number"]
	}
	for _, n := range []string{"0", "3", "1"} {
		if got := seq(`{"type":"x","sequence_number":` + n + `}`); got != json.Number(n) {
			t.Fatalf("before the fallback: %v, want %s", got, n)
		}
	}
	s.Adopt("", nil)
	if got := seq(`{"type":"x","sequence_number":0}`); got != json.Number("4") {
		t.Fatalf("after the fallback: %v", got)
	}
	if got := seq(`{"type":"x","sequence_number":9}`); got != json.Number("9") {
		t.Fatalf("a later number: %v", got)
	}
	if got := seq(`{"type":"x"}`); got != nil {
		t.Fatalf("no number: %v", got)
	}
	if s.Last() != 9 {
		t.Fatalf("last %d", s.Last())
	}
}

func TestStitchSeam(t *testing.T) {
	t.Parallel()
	s := midstream.NewStitch()
	s.Adopt("Hello \n", nil)
	delta := func(d string) any {
		return decode(t, string(s.Event([]byte(`{"type":"response.output_text.delta","delta":`+quote(d)+`}`))))["delta"]
	}
	if got := delta(" "); got != "" {
		t.Fatalf("first %q", got)
	}
	if got := delta("\nworld "); got != "world " {
		t.Fatalf("second %q", got)
	}
	if got := delta(" "); got != " " {
		t.Fatalf("third %q", got)
	}
}

// The text the client got: every text delta as it was sent, the seam left out.
func TestStitchText(t *testing.T) {
	t.Parallel()
	s := midstream.NewStitch()
	ev := func(d string) { s.Event([]byte(`{"type":"response.output_text.delta","delta":` + quote(d) + `}`)) }
	ev("Hello ")
	s.Adopt(s.Text(), nil)
	ev(" there")
	if got := s.Text(); got != "Hello there" {
		t.Fatalf("%q", got)
	}
}

func TestStitchUsage(t *testing.T) {
	t.Parallel()
	s := midstream.NewStitch()
	s.Adopt("", &midstream.Usage{Input: 3, Output: 4, Total: 7})
	got := decode(t, string(s.Event([]byte(`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":20,"total_tokens":30}}}`))))
	want := map[string]any{"input_tokens": json.Number("13"), "output_tokens": json.Number("24"), "total_tokens": json.Number("37")}
	if diff := different(want, got["response"].(map[string]any)["usage"]); diff != "" {
		t.Fatal(diff)
	}
	// without a usage, nothing is added
	got = decode(t, string(s.Event([]byte(`{"type":"response.completed","response":{"id":"r","usage":null}}`))))
	if got["response"].(map[string]any)["usage"] != nil {
		t.Fatal("usage made up")
	}
}

func TestContinuable(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]bool{0: true, 500: true, 503: true, 529: true, 429: true, 400: false, 408: false} {
		if got := midstream.Continuable(status); got != want {
			t.Errorf("%d: %v", status, got)
		}
	}
}

// different describes how got differs from want; empty when they are equal.
func different(want, got any) string {
	if reflect.DeepEqual(want, got) {
		return ""
	}
	w, _ := json.Marshal(want)
	g, _ := json.Marshal(got)
	return fmt.Sprintf("want %s\ngot  %s", w, g)
}

// A chat stream sent output once its first choice generated something, which a role, a refusal, a finish
// reason, a later choice or any number of empty chunks is not.
func TestProgressChat(t *testing.T) {
	t.Parallel()
	for chunk, want := range map[string]bool{
		`{"choices":[{"delta":{"content":"a"}}]}`:                                   true,
		`{"choices":[{"delta":{"reasoning_content":"a"}}]}`:                         true,
		`{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`:                      true,
		`{"choices":[{"delta":{"annotations":[{"type":"url_citation"}]}}]}`:         true,
		`{"choices":[{"delta":{"role":"assistant","content":"","tool_calls":[]}}]}`: false,
		`{"choices":[{"delta":{"refusal":"no"}}]}`:                                  false,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`:                         false,
		`{"choices":[{"delta":{}},{"delta":{"content":"a"}}]}`:                      false,
		`{"choices":[]}`: false,
		`x`:              false,
	} {
		var p midstream.Progress
		for range midstream.MaxHeld + 1 {
			p.See(hook.CallTypeCompletion, []byte(chunk))
		}
		if got := p.Output(); got != want {
			t.Errorf("%s: output %v, want %v", chunk, got, want)
		}
	}
}
