package apiformat_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// marker is a guardrail that blocks a text with BLOCKME in it and masks MASKME as {NAME}.
func marker(masksResponse bool) *fakeGuard {
	return &fakeGuard{
		base: guardrail.Base{Name: "g", MaskResponseContent: masksResponse},
		apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
			out := in
			out.Texts = nil
			for _, t := range in.Texts {
				if strings.Contains(t, "BLOCKME") {
					return in, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "blocked"}}
				}
				out.Texts = append(out.Texts, strings.ReplaceAll(t, "MASKME", "{NAME}"))
			}
			return out, nil
		},
	}
}

func (f *fakeGuard) texts() [][]string {
	var out [][]string
	for _, in := range f.seen {
		out = append(out, in.Texts)
	}
	return out
}

func streamOf(ct hook.CallType, datas ...string) *apiformat.Stream {
	s := &apiformat.Stream{}
	asm := apiformat.NewStreamAssembler(ct)
	for _, d := range datas {
		asm.Add([]byte(d))
		s.Events = append(s.Events, sse.Event{Data: d, Raw: sse.Encode("", []byte(d))})
	}
	s.Response = asm.Response()
	return s
}

// sent is what the client gets, as one text.
func sent(s *apiformat.Stream) string {
	var b strings.Builder
	for _, ev := range s.Events {
		b.Write(ev.Raw)
	}
	return b.String()
}

func deltas(t *testing.T, s *apiformat.Stream, typ string) []string {
	t.Helper()
	var out []string
	for _, ev := range s.Events {
		var data map[string]any
		if err := json.Unmarshal([]byte(ev.Data), &data); err != nil {
			t.Fatalf("event %q: %v", ev.Data, err)
		}
		if data["type"] == typ {
			d, _ := data["delta"].(string)
			out = append(out, d)
		}
	}
	return out
}

func guardStream(t *testing.T, ct hook.CallType, g *fakeGuard, s *apiformat.Stream) error {
	t.Helper()
	return s.Guard(context.Background(), g, &hook.Request{CallType: ct, Model: "m"})
}

var responsesMasked = []string{
	`{"type":"response.created","sequence_number":0,"response":{"id":"r","output":[]}}`,
	`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"reasoning","id":"rs","summary":[]}}`,
	`{"type":"response.reasoning_summary_part.added","sequence_number":2,"output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`,
	`{"type":"response.reasoning_summary_text.delta","sequence_number":3,"output_index":0,"summary_index":0,"delta":"sum MAS"}`,
	`{"type":"response.reasoning_summary_text.delta","sequence_number":4,"output_index":0,"summary_index":0,"delta":"KME"}`,
	`{"type":"response.reasoning_summary_text.done","sequence_number":5,"output_index":0,"summary_index":0,"text":"sum MASKME"}`,
	`{"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"sum MASKME"}]}}`,
	`{"type":"response.output_text.delta","sequence_number":7,"output_index":1,"content_index":0,"delta":"a MASK"}`,
	`{"type":"response.output_text.delta","sequence_number":8,"output_index":1,"content_index":0,"delta":"ME"}`,
	`{"type":"response.output_text.done","sequence_number":9,"output_index":1,"content_index":0,"text":"a MASKME"}`,
	`{"type":"response.completed","sequence_number":10,"response":{"id":"r","output":[` +
		`{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"sum MASKME"}]},` +
		`{"type":"message","content":[{"type":"output_text","text":"a MASKME"}]}],"usage":{"input_tokens":5}}}`,
}

func TestGuardResponsesStream(t *testing.T) {
	t.Parallel()
	scanned := [][]string{{"a MASKME"}, {"sum MASKME"}}
	test := func(t *testing.T, masksResponse bool) {
		t.Helper()
		t.Parallel()
		g, s := marker(masksResponse), streamOf(hook.CallTypeResponses, responsesMasked...)
		if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
			t.Fatal(err)
		}
		if got := g.texts(); !slices.EqualFunc(got, scanned, slices.Equal) {
			t.Errorf("scanned %q, want %q", got, scanned)
		}
		if strings.Contains(sent(s), "MAS") {
			t.Errorf("a masked text was sent:\n%s", sent(s))
		}
		if got, want := deltas(t, s, "response.output_text.delta"), []string{"a {NAME}", ""}; !slices.Equal(got, want) {
			t.Errorf("text deltas %q, want %q", got, want)
		}
		if got, want := deltas(t, s, "response.reasoning_summary_text.delta"), []string{"sum {NAME}", ""}; !slices.Equal(got, want) {
			t.Errorf("summary deltas %q, want %q", got, want)
		}
		if b, _ := json.Marshal(s.Response); strings.Contains(string(b), "MASKME") {
			t.Errorf("logged response %s", b)
		}
	}
	// what is masked is masked in every event, whether or not mask_response_content asks for it
	t.Run("mask_response_content", func(t *testing.T) { test(t, true) })
	t.Run("default", func(t *testing.T) { test(t, false) })
}

// A text that streamed without coming back in the final response, or whose stream never sent one, is
// scanned all the same.
func TestGuardResponsesStreamOutsideFinal(t *testing.T) {
	t.Parallel()
	const reasoning = `{"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"th BLOCKME"}`
	const created = `{"type":"response.created","response":{"id":"r","output":[]}}`
	for name, events := range map[string][]string{
		"not in the final response": {created, reasoning, `{"type":"response.completed","response":{"id":"r","output":[{"type":"message","content":[{"type":"output_text","text":"fine"}]}]}}`},
		"no final response":         {created, reasoning},
		"of a stream continued":     {created, reasoning, created, `{"type":"response.completed","response":{"id":"r","output":[]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := guardStream(t, hook.CallTypeResponses, marker(false), streamOf(hook.CallTypeResponses, events...)); !guardrail.IsBlock(err) {
				t.Errorf("err = %v, want a block", err)
			}
		})
	}
}

// A text that runs over the seam of a stream a fallback continued is checked as one, and when it is
// masked nothing of the earlier stream is sent.
func TestGuardContinuedResponsesStream(t *testing.T) {
	t.Parallel()
	events := []string{
		`{"type":"response.created","response":{"id":"r1","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"it is MAS"}`,
		`{"type":"response.created","response":{"id":"r2","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"KME"}`,
		`{"type":"response.completed","response":{"id":"r2","output":[{"type":"message","content":[{"type":"output_text","text":"KME"}]}]}}`,
	}
	g, s := marker(true), streamOf(hook.CallTypeResponses, events...)
	s.Earlier = "it is MAS"
	if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
		t.Fatal(err)
	}
	if got := g.texts(); len(got) != 1 || !slices.Equal(got[0], []string{"it is MASKME"}) {
		t.Errorf("scanned %q", got)
	}
	if got, want := deltas(t, s, "response.output_text.delta"), []string{"it is {NAME}"}; !slices.Equal(got, want) {
		t.Errorf("deltas %q, want %q", got, want)
	}
}

// What a guardrail masked of a stream that a fallback continued stays masked when the next one checks it.
func TestGuardContinuedStreamTwice(t *testing.T) {
	t.Parallel()
	masking := func(word string, masks bool) *fakeGuard {
		return &fakeGuard{base: guardrail.Base{Name: word, MaskResponseContent: masks}, apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
			in.Texts = slices.Clone(in.Texts)
			for i, text := range in.Texts {
				in.Texts[i] = strings.ReplaceAll(text, word, "X")
			}
			return in, nil
		}}
	}
	for _, words := range [][]string{{"SECRET", "OTHER"}, {"nothing", "SECRET", "OTHER"}, {"SECRET", "nothing", "OTHER"}} {
		for _, first := range []bool{true, false} {
			s := streamOf(hook.CallTypeResponses,
				`{"type":"response.created","response":{"id":"r1","output":[]}}`,
				`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"SECRET "}`,
				`{"type":"response.created","response":{"id":"r2","output":[]}}`,
				`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"OTHER"}`,
				`{"type":"response.completed","response":{"id":"r2","output":[{"type":"message","content":[{"type":"output_text","text":"OTHER"}]}]}}`)
			s.Earlier = "SECRET "
			for i, word := range words {
				g := masking(word, first || i == len(words)-1)
				if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
					t.Fatal(err)
				}
				if seen := strings.Join(g.texts()[0], "|"); strings.Count(seen, " ") != 1 {
					t.Errorf("%v: %s scanned %q", words, word, seen)
				}
			}
			if got := sent(s); strings.Contains(got, "SECRET") || strings.Contains(got, "OTHER") || !strings.Contains(got, `"text":"X X"`) {
				t.Errorf("%v, all mask events %v: sent %s", words, first, got)
			}
		}
	}
}

// The client gets the text of the streams a fallback continued, though a guardrail masks another part of them and
// though the stream that answered has no text to put it into.
func TestGuardContinuedStreamKeepsItsText(t *testing.T) {
	t.Parallel()
	const earlierText, call, message = `{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":"m1","delta":"early text"}`,
		`{"type":"function_call","id":"f1","call_id":"c1","name":"f","arguments":"{}"}`,
		`{"type":"message","id":"m2","content":[{"type":"output_text","text":"late"}]}`
	stream := func(why, text, answer string) *apiformat.Stream {
		s := streamOf(hook.CallTypeResponses,
			`{"type":"response.created","response":{"id":"r0","output":[]}}`,
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"item_id":"q0","delta":"`+why+`"}`,
			`{"type":"response.created","response":{"id":"r1","output":[]}}`,
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"item_id":"q1","delta":"because"}`,
			strings.Replace(earlierText, "early text", text, 1),
			`{"type":"response.created","response":{"id":"r2","output":[]}}`,
			`{"type":"response.output_item.done","output_index":0,"item":`+answer+`}`,
			`{"type":"response.completed","response":{"id":"r2","output":[`+answer+`]}}`)
		s.Earlier = text
		return s
	}
	for name, tt := range map[string]struct {
		why, text, answer string
		texts, reasoning  []string
	}{
		"nothing masked":           {"why", "early text", call, []string{"early text"}, []string{"why", "because"}},
		"reasoning masked":         {"MASKME", "early text", message, []string{"early text"}, []string{"{NAME}", "because"}},
		"text before a call":       {"why", "early MASKME", call, []string{"early {NAME}"}, []string{"why", "because"}},
		"both before a call":       {"MASKME", "early MASKME", call, []string{"early {NAME}"}, []string{"{NAME}", "because"}},
		"no text":                  {"MASKME", "", call, nil, []string{"{NAME}", "because"}},
		"text joined to a message": {"why", "early MASKME ", message, nil, []string{"why", "because"}},
	} {
		s := stream(tt.why, tt.text, tt.answer)
		for range 2 {
			if err := guardStream(t, hook.CallTypeResponses, marker(true), s); err != nil {
				t.Fatal(err)
			}
			if got := sent(s); strings.Contains(got, "MASKME") {
				t.Errorf("%s: sent %s", name, got)
			}
			if name == "nothing masked" {
				continue
			}
			if got := deltas(t, s, "response.output_text.delta"); !slices.Equal(got, tt.texts) {
				t.Errorf("%s: text %q, want %q", name, got, tt.texts)
			}
			if got := deltas(t, s, "response.reasoning_summary_text.delta"); !slices.Equal(got, tt.reasoning) {
				t.Errorf("%s: reasoning %q, want %q", name, got, tt.reasoning)
			}
			if name == "text joined to a message" && !strings.Contains(sent(s), `"early {NAME} late"`) {
				t.Errorf("%s: sent %s", name, sent(s))
			}
		}
	}

	// the first guardrail masks the seam in the final event alone, the second one the events of the streams
	s := stream("why SECRET", "early MASKME ", message)
	s.Events = append(s.Events[:6:6], append(streamOf(hook.CallTypeResponses,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"late"}`).Events, s.Events[7:]...)...)
	second := &fakeGuard{base: guardrail.Base{Name: "second", MaskResponseContent: true}, apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
		in.Texts = slices.Clone(in.Texts)
		for i := range in.Texts {
			in.Texts[i] = strings.ReplaceAll(in.Texts[i], "SECRET", "X")
		}
		return in, nil
	}}
	for _, g := range []*fakeGuard{marker(false), second} {
		if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
			t.Fatal(err)
		}
	}
	if got := deltas(t, s, "response.output_text.delta"); !slices.Equal(got, []string{"early {NAME} late"}) || strings.Contains(sent(s), "SECRET") {
		t.Errorf("two guardrails: text %q, sent %s", got, sent(s))
	}
}

func TestGuardResponsesReasoningPlaces(t *testing.T) {
	t.Parallel()
	resp := jsonMap(t, `{"output":[
		{"type":"reasoning","summary":[{"type":"summary_text","text":"MASKME one"}],"content":[{"type":"reasoning_text","text":"MASKME two"}],
		 "encrypted_content":"[{\"type\":\"thinking\",\"thinking\":\"MASKME one\",\"signature\":\"s\"}]"},
		{"type":"compaction","encrypted_content":"{\"type\":\"compaction\",\"content\":\"MASKME said\"}"},
		{"type":"message","content":[{"type":"output_text","text":"answer"},{"type":"refusal","refusal":"MASKME no"}]}],
		"provider_specific_fields":{"thinking_blocks":[{"type":"thinking","thinking":"MASKME three","signature":"s"}]}}`)
	g := marker(false)
	req := &hook.Request{CallType: hook.CallTypeResponses}
	if err := apiformat.GuardResponse(context.Background(), g, req, resp, guardrail.PostCall); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"MASKME said", "answer", "MASKME no"}, {"MASKME one", "MASKME two", "MASKME three"}}
	if got := g.texts(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("scanned %q, want %q", got, want)
	}
	if b, _ := json.Marshal(resp); strings.Contains(string(b), "MASKME") || strings.Count(string(b), "{NAME}") != 6 ||
		strings.Contains(string(b), `"s"`) || strings.Contains(string(b), `\"s\"`) {
		t.Errorf("masked response %s", b)
	}
}

func TestGuardChatStream(t *testing.T) {
	t.Parallel()
	g, s := marker(false), streamOf(hook.CallTypeCompletion,
		`{"id":"c","created":1,"model":"m","service_tier":"flex","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
		`{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"a MAS"}}]}`,
		`{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"KME"}}]}`,
		`{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{"refusal":"no BLOCKME"}}]}`,
		`{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`,
		`[DONE]`)
	if err := guardStream(t, hook.CallTypeCompletion, g, s); err != nil {
		t.Fatal(err)
	}
	if got := g.texts(); len(got) != 1 || !slices.Equal(got[0], []string{"a MASKME"}) {
		t.Errorf("scanned %q", got)
	}
	if len(s.Events) != 2 || s.Events[1].Data != "[DONE]" {
		t.Fatalf("events:\n%s", sent(s))
	}
	chunk := jsonMap(t, s.Events[0].Data)
	choice := chunk["choices"].([]any)[0].(map[string]any)
	delta := choice["delta"].(map[string]any)
	if chunk["object"] != "chat.completion.chunk" || chunk["service_tier"] != "flex" || choice["finish_reason"] != "tool_calls" || delta["content"] != "a {NAME}" ||
		delta["refusal"] != nil || delta["tool_calls"].([]any)[0].(map[string]any)["index"] != 0.0 || chunk["usage"] == nil {
		t.Errorf("chunk %s", s.Events[0].Data)
	}
}

var messagesMasked = []string{
	`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"c","content":[],"usage":{"input_tokens":5,"output_tokens":1,"cache_read_input_tokens":4}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"f","input":{}}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":1}"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"a MAS"}}`,
	`{"type":"content_block_stop","index":1}`,
	`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"KME"}}`,
	`{"type":"content_block_stop","index":2}`,
	`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":7}}`,
	`{"type":"message_stop"}`,
}

func TestGuardMessagesStream(t *testing.T) {
	t.Parallel()
	t.Run("clean", func(t *testing.T) {
		t.Parallel()
		s := streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		g := marker(false)
		g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) { return in, nil }
		before := sent(s)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, g, s); err != nil || sent(s) != before {
			t.Errorf("%v: events changed:\n%s", err, sent(s))
		}
	})
	masked := func(t *testing.T, masksResponse bool) {
		t.Helper()
		t.Parallel()
		g, s := marker(masksResponse), streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, g, s); err != nil {
			t.Fatal(err)
		}
		if got := g.texts(); len(got) != 1 || !slices.Equal(got[0], []string{"a MASKME"}) {
			t.Errorf("scanned %q", got)
		}
		var types []string
		asm := apiformat.NewStreamAssembler(hook.CallTypeAnthropicMessages)
		for _, ev := range s.Events {
			types = append(types, ev.Name)
			asm.Add([]byte(ev.Data))
		}
		want := []string{
			"message_start", "content_block_start", "content_block_delta", "content_block_stop",
			"content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop",
		}
		if !slices.Equal(types, want) {
			t.Errorf("events %q, want %q", types, want)
		}
		resp := asm.Response()
		content, _ := json.Marshal(resp["content"])
		if string(content) != `[{"text":"a {NAME}","type":"text"},{"id":"t","input":{"q":1},"name":"f","type":"tool_use"}]` {
			t.Errorf("content %s", content)
		}
		usage, _ := json.Marshal(resp["usage"])
		if string(usage) != `{"cache_read_input_tokens":4,"input_tokens":5,"output_tokens":7}` || resp["stop_reason"] != "tool_use" {
			t.Errorf("usage %s, stop_reason %v", usage, resp["stop_reason"])
		}
	}
	t.Run("mask_response_content", func(t *testing.T) { masked(t, true) })
	t.Run("default", func(t *testing.T) { masked(t, false) })
	t.Run("cache usage as decoded with its digits", func(t *testing.T) {
		t.Parallel()
		s := streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		s.Response["usage"].(map[string]any)["cache_read_input_tokens"] = json.Number("4")
		if err := guardStream(t, hook.CallTypeAnthropicMessages, marker(true), s); err != nil {
			t.Fatal(err)
		}
		if got := sent(s); !strings.Contains(got, `"cache_read_input_tokens":4`) {
			t.Errorf("sent %s", got)
		}
	})
	t.Run("block with mask_response_content", func(t *testing.T) {
		t.Parallel()
		g, s := marker(true), streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) {
			return in, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "blocked"}}
		}
		if err := guardStream(t, hook.CallTypeAnthropicMessages, g, s); err != nil {
			t.Fatal(err)
		}
		if got, want := sent(s), "event: error\ndata: {\"error\":{\"message\":\"blocked\",\"type\":\"guardrail_error\"},\"type\":\"error\"}\n\n"; got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
	})
	t.Run("failed check with mask_response_content", func(t *testing.T) {
		t.Parallel()
		g, s := marker(true), streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) {
			return in, &hook.ServiceError{StatusCode: 500, Message: "boom"}
		}
		err := guardStream(t, hook.CallTypeAnthropicMessages, g, s)
		if _, ok := errors.AsType[*hook.ServiceError](err); !ok {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("failed stream with mask_response_content", func(t *testing.T) {
		t.Parallel()
		g := marker(true)
		s := streamOf(hook.CallTypeAnthropicMessages, append(messagesMasked[:6:6], `{"type":"error","error":{"type":"overloaded_error"}}`)...)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, g, s); err != nil {
			t.Fatal(err)
		}
		if len(g.seen) != 0 || len(s.Events) != 1 || strings.Contains(sent(s), "MAS") {
			t.Errorf("scanned %q, sent %q", g.texts(), sent(s))
		}
	})
}

// A mask reaches the results of the MCP tools the provider ran, and a stream that failed after what is masked is
// refused: no event may tell it.
func TestGuardMessagesStreamParts(t *testing.T) {
	t.Parallel()
	events := []string{
		`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":5}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"mcp_tool_result","tool_use_id":"t","is_error":false,"content":[{"type":"text","text":"got MASKME"}]}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`,
	}
	s := streamOf(hook.CallTypeAnthropicMessages, events...)
	if err := guardStream(t, hook.CallTypeAnthropicMessages, marker(false), s); err != nil {
		t.Fatal(err)
	}
	if got := sent(s); strings.Contains(got, "MASKME") || !strings.Contains(got, "got {NAME}") || !strings.Contains(got, `"message_stop"`) {
		t.Errorf("sent %s", got)
	}
	cut := messagesMasked[:len(messagesMasked)-2]
	for want, events := range map[string][]string{
		"could not be assembled": cut,
		"overloaded":             append(slices.Clone(cut), `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`),
	} {
		s := streamOf(hook.CallTypeAnthropicMessages, events...)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, marker(false), s); err != nil {
			t.Fatal(err)
		}
		if got := sent(s); strings.Contains(got, "MASKME") || strings.Contains(got, "{NAME}") || len(s.Events) != 1 || !strings.Contains(got, want) {
			t.Errorf("sent %s", got)
		}
	}
}
