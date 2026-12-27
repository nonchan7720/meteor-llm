package apiformat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	t.Run("mask_response_content", func(t *testing.T) {
		t.Parallel()
		g, s := marker(true), streamOf(hook.CallTypeResponses, responsesMasked...)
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
	})
	t.Run("final event only", func(t *testing.T) {
		t.Parallel()
		g, s := marker(false), streamOf(hook.CallTypeResponses, responsesMasked...)
		if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
			t.Fatal(err)
		}
		last := len(s.Events) - 1
		for i, ev := range s.Events[:last] {
			if ev.Data != responsesMasked[i] {
				t.Errorf("event %d changed: %s", i, ev.Data)
			}
		}
		if strings.Contains(s.Events[last].Data, "MASKME") {
			t.Errorf("final event %s", s.Events[last].Data)
		}
	})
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
	if got, want := deltas(t, s, "response.output_text.delta"), []string{"", "it is {NAME}"}; !slices.Equal(got, want) {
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

// Whatever a guardrail masks of the streams a fallback continued, the client gets all of them, with the masks: the
// same events, none of them unchecked.
func TestGuardContinuedStreamKeepsItsParts(t *testing.T) {
	t.Parallel()
	const (
		created  = `{"type":"response.created","response":{"id":"r","output":[]}}`
		why      = `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"item_id":"q","delta":"why MASKME"}`
		because  = `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"item_id":"q","delta":"because"}`
		refusal  = `{"type":"response.refusal.delta","output_index":1,"content_index":1,"item_id":"m","delta":"no MASKME"}`
		refused  = `{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"m","content":[{"type":"output_text","text":"%[1]s","logprobs":[{"token":"%[1]s"}]},{"type":"refusal","refusal":"no MASKME"}]}}`
		called   = `{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"f","call_id":"c","name":"f","arguments":"{}"}}`
		answered = `{"type":"response.output_item.done","output_index":0,"item":%s}`
		final    = `{"type":"response.completed","response":{"id":"r","output":[%s]}}`
		message  = `{"type":"message","id":"n","content":[{"type":"output_text","text":"late"}]}`
		call     = `{"type":"function_call","id":"g","call_id":"d","name":"g","arguments":"{}"}`
	)
	say := func(text string) string {
		return `{"type":"response.output_text.delta","output_index":1,"content_index":0,"item_id":"m","delta":"` + text + `","logprobs":[{"token":"` + text + `"}]}`
	}
	for name, tt := range map[string]struct {
		events  []string
		earlier string
	}{
		"clean text":            {[]string{created, say("early "), say("text ")}, "early text "},
		"text":                  {[]string{created, say("early MAS"), say("KME ")}, "early MASKME "},
		"reasoning":             {[]string{created, why}, ""},
		"reasoning and text":    {[]string{created, why, say("early "), say("text ")}, "early text "},
		"two streams":           {[]string{created, why, say("early "), created, because, say("MASKME ")}, "early MASKME "},
		"a second, empty one":   {[]string{created, why, say("early MASKME "), created}, "early MASKME "},
		"a refusal and a call":  {[]string{created, why, say("early "), refusal, fmt.Sprintf(refused, "early "), called}, "early "},
		"masked and a call":     {[]string{created, say("early MASKME "), refusal, fmt.Sprintf(refused, "early MASKME "), called}, "early MASKME "},
		"text not streamed":     {[]string{created, fmt.Sprintf(refused, "a MASKME")}, ""},
		"text without its item": {[]string{created, `{"type":"response.output_text.delta","delta":"early MASKME "}`, why}, "early MASKME "},
	} {
		for ending, last := range map[string][]string{
			"message":      {created, fmt.Sprintf(answered, message), fmt.Sprintf(final, message)},
			"call":         {created, fmt.Sprintf(answered, call), fmt.Sprintf(final, call)},
			"not finished": {created, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"late"}`},
		} {
			for _, masks := range [][]bool{{true}, {true, true}, {false, true}, {true, false}, {false, true, true}} {
				name := fmt.Sprintf("%s, then a %s, %v", name, ending, masks)
				events := slices.Concat(tt.events, last)
				s := streamOf(hook.CallTypeResponses, events...)
				s.Earlier = tt.earlier
				for _, mask := range masks {
					g := marker(true)
					if !mask {
						g = &fakeGuard{base: guardrail.Base{MaskResponseContent: true}, apply: func(in guardrail.Inputs) (guardrail.Inputs, error) { return in, nil }}
					}
					if err := guardStream(t, hook.CallTypeResponses, g, s); err != nil {
						t.Fatal(err)
					}
				}
				if got := sent(s); strings.Contains(got, "MASKME") || len(s.Events) != len(events) || strings.Count(got, `"function_call"`) != strings.Count(strings.Join(events, ""), `"function_call"`) {
					t.Errorf("%s: sent %s", name, got)
				}
				want := strings.ReplaceAll(tt.earlier, "MASKME", "{NAME}")
				if ending != "call" {
					want += "late"
				}
				text := strings.Join(deltas(t, s, "response.output_text.delta"), "")
				if ending == "message" && !strings.HasSuffix(text, "late") {
					// it is not streamed: the final event alone has it
					text += "late"
				}
				if final := `"text":"` + want + `"`; text != want && !strings.Contains(sent(s), final) {
					t.Errorf("%s: text %q, want %q", name, text, want)
				}
				for typ, original := range map[string]string{"response.reasoning_summary_text.delta": "", "response.refusal.delta": ""} {
					for _, ev := range events {
						if m := jsonMap(t, ev); m["type"] == typ {
							original += m["delta"].(string)
						}
					}
					if got := strings.Join(deltas(t, s, typ), ""); got != strings.ReplaceAll(original, "MASKME", "{NAME}") {
						t.Errorf("%s: %s %q, was %q", name, typ, got, original)
					}
				}
			}
		}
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
	t.Run("block only", func(t *testing.T) {
		t.Parallel()
		g, s := marker(false), streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		before := sent(s)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, g, s); err != nil {
			t.Fatal(err)
		}
		if got := g.texts(); len(got) != 1 || !slices.Equal(got[0], []string{"a MASKME"}) {
			t.Errorf("scanned %q", got)
		}
		if sent(s) != before {
			t.Errorf("events changed:\n%s", sent(s))
		}
	})
	t.Run("mask_response_content", func(t *testing.T) {
		t.Parallel()
		s := streamOf(hook.CallTypeAnthropicMessages, messagesMasked...)
		if err := guardStream(t, hook.CallTypeAnthropicMessages, marker(true), s); err != nil {
			t.Fatal(err)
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
	})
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

// TestGuardChatStreamFields rebuilds the fields of a message that are neither text nor a call, as LiteLLM's
// stream_chunk_builder joins them.
func TestGuardChatStreamFields(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ deltas, want []string }{
		"thinking blocks": {
			[]string{
				`{"thinking_blocks":[{"type":"thinking","thinking":"I th","signature":""}],"reasoning_content":"I th"}`,
				`{"thinking_blocks":[{"type":"thinking","thinking":"ink"}],"reasoning_content":"ink"}`,
				`{"thinking_blocks":[{"type":"thinking","thinking":"","signature":"s1"}]}`,
				`{"thinking_blocks":[{"type":"redacted_thinking","data":"ZGF0YQ=="}]}`,
				`{"thinking_blocks":[{"type":"thinking","thinking":"b","signature":"s2"}]}`,
			},
			[]string{`"thinking_blocks":[{"index":0,"signature":"s1","thinking":"I think","type":"thinking"},` +
				`{"data":"ZGF0YQ==","index":1,"type":"redacted_thinking"},{"index":2,"signature":"s2","thinking":"b","type":"thinking"}]`,
				`"reasoning_content":"I think"`},
		},
		"reasoning":     {[]string{`{"reasoning":"I th"}`, `{"reasoning":"ink"}`}, []string{`"reasoning_content":"I think"`}},
		"function call": {[]string{`{"function_call":{"name":"f","arguments":""}}`, `{"function_call":{"arguments":"{\"a\":"}}`, `{"function_call":{"arguments":"1}"}}`}, []string{`"function_call":{"arguments":"{\"a\":1}","name":"f"}`}},
		"images":        {[]string{`{"images":[{"index":0}]}`, `{"images":[{"index":1}]}`}, []string{`"images":[{"index":0},{"index":1}]`}},
		"annotations": {
			[]string{`{"annotations":[{"type":"url_citation","n":1}]}`, `{"annotations":[{"type":"url_citation","n":2},{"type":"file","n":3}]}`},
			[]string{`"annotations":[{"n":1,"type":"url_citation"},{"n":2,"type":"url_citation"}]`, `"provider_specific_fields":{"annotations":[{"n":3,"type":"file"}]}`},
		},
		"audio": {
			[]string{`{"audio":{"id":"au","data":"QQ==","transcript":"he"}}`, `{"audio":{"data":"Qg==","transcript":"llo","expires_at":5}}`},
			[]string{`"audio":{"data":"QUI=","expires_at":5,"id":"au","transcript":"hello"}`},
		},
		"provider fields": {
			[]string{`{"provider_specific_fields":{"a":1,"citation":["x"]}}`, `{"provider_specific_fields":{"b":2,"citation":["y"]}}`},
			[]string{`"provider_specific_fields":{"a":1,"b":2,"citations":[["x"],["y"]]}`},
		},
		"citations that are no lists": {
			[]string{`{"provider_specific_fields":{"citation":{"n":1}}}`, `{"provider_specific_fields":{"citation":{"n":2}}}`},
			[]string{`"provider_specific_fields":{"citations":[[{"n":1},{"n":2}]]}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var chunks []string
			for _, d := range append(tt.deltas, `{"content":"a MASKME"}`) {
				chunks = append(chunks, `{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":`+d+`}]}`)
			}
			s := streamOf(hook.CallTypeCompletion, append(chunks, `[DONE]`)...)
			if err := guardStream(t, hook.CallTypeCompletion, marker(false), s); err != nil {
				t.Fatal(err)
			}
			for _, want := range append(tt.want, `"content":"a {NAME}"`) {
				if !strings.Contains(s.Events[0].Data, want) {
					t.Errorf("sent %s\nwant %s", s.Events[0].Data, want)
				}
			}
		})
	}
}

// TestGuardResponsesStreamRemains masks a text wherever else its stream says it: in an event that does not name its
// output item, in a part announced with text, and in the pieces of it that provider_specific_fields kept.
func TestGuardResponsesStreamRemains(t *testing.T) {
	t.Parallel()
	const (
		created = `{"type":"response.created","response":{"id":"r","output":[]}}`
		final   = `{"type":"response.completed","response":{"id":"r","output":[%s]%s}}`
		answer  = `{"type":"message","content":[{"type":"output_text","text":"a MASKME b"}]}`
		thought = `{"type":"reasoning","summary":[{"type":"summary_text","text":"the MASKME b"}]}`
	)
	for name, tt := range map[string]struct {
		events []string
		// want is in what is sent, text what its text deltas and announced parts say
		want, text string
	}{
		"no output index": {[]string{
			created, `{"type":"response.output_text.delta","delta":"a MAS"}`, `{"type":"response.output_text.delta","delta":"KME b"}`,
			fmt.Sprintf(final, answer, ""),
		}, `"text":"a {NAME} b"`, "a {NAME} b"},
		"no output index and no final event": {[]string{
			created, `{"type":"response.output_text.delta","delta":"a MAS"}`, `{"type":"response.output_text.delta","delta":"KME b"}`,
			`{"type":"response.reasoning_text.delta","delta":"the MASKME"}`,
		}, `"delta":"the {NAME}"`, "a {NAME} b"},
		"a part announced with text": {[]string{
			created, `{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":"a MAS"}}`,
			`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"KME b"}`,
			fmt.Sprintf(final, answer, ""),
		}, `"text":"a {NAME} b"`, "a {NAME} b"},
		"a part announced with the tokens of its text": {[]string{
			created, `{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","logprobs":[{"token":"MASKME"}]}}`,
			`{"type":"response.content_part.added","output_index":0,"content_index":1,"part":{"type":"output_text","text":"","logprobs":[{"token":"kept"}]}}`,
			`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"a MASKME b"}`,
			fmt.Sprintf(final, answer, ""),
		}, `"logprobs":[{"token":"kept"}]`, "a {NAME} b"},
		"the last piece of a thought": {[]string{
			created, fmt.Sprintf(final, thought, `,"provider_specific_fields":{"reasoningContent":{"text":"KME b"},"thinking_blocks":[{"type":"thinking","thinking":"KME b"}],"n":" b"}`),
		}, `"n":" b"`, ""},
		"a source of the answer": {[]string{
			created, fmt.Sprintf(final, answer, `,"provider_specific_fields":{"citationsContent":{"content":[{"text":"MASKME b"}],"title":"T"},"list":["SKME","b"]}`),
		}, `"citationsContent":{"content":[{"text":""}],"title":"T"},"list":["","b"]`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := streamOf(hook.CallTypeResponses, tt.events...)
			if err := guardStream(t, hook.CallTypeResponses, marker(true), s); err != nil {
				t.Fatal(err)
			}
			logged, _ := json.Marshal(s.Response)
			for _, got := range []string{sent(s), string(logged)} {
				if strings.Contains(got, "MAS") || strings.Contains(got, "KME") {
					t.Errorf("masked text left: %s", got)
				}
			}
			if !strings.Contains(sent(s), tt.want) {
				t.Errorf("sent %s, want %s", sent(s), tt.want)
			}
			text := ""
			for _, ev := range s.Events {
				m := jsonMap(t, ev.Data)
				switch m["type"] {
				case "response.output_text.delta":
					text += m["delta"].(string)
				case "response.content_part.added":
					text += m["part"].(map[string]any)["text"].(string)
				}
			}
			if text != tt.text {
				t.Errorf("text %q, want %q", text, tt.text)
			}
		})
	}
}
