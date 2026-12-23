package apiformat_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// recordingGuard masks MASKME in the texts it reads, and says that it was "Zoe Doe", which the other fields of the
// answers below have.
type recordingGuard struct{ *fakeGuard }

func (r recordingGuard) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, req *hook.Request, it guardrail.InputType) (guardrail.Inputs, error) {
	if slices.ContainsFunc(in.Texts, func(s string) bool { return strings.Contains(s, "MASKME") }) {
		guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"piiEntities": []any{map[string]any{"match": "Zoe Doe", "action": "ANONYMIZED"}}}})
	}
	return r.fakeGuard.ApplyGuardrail(ctx, in, req, it)
}

const (
	quotedChat = `{"id":"c","choices":[{"index":0,"finish_reason":"stop","logprobs":{"content":[{"token":"Zoe"},{"token":" Doe"}]},"message":{"role":"assistant","content":"a MASKME",
		"reasoning_content":"thought Zoe Doe","annotations":[{"type":"url_citation","url_citation":{"title":"About zoe  doe","url":"https://a.b/Zoe-Doe","start_index":1}}],
		"provider_specific_fields":{"citations":[[{"type":"web_search_result_location","cited_text":"Zoe Doe","title":"Zoe Doe"}]],"thinking_blocks":[{"type":"thinking","thinking":"thought Zoe Doe"}]},
		"tool_calls":[{"id":"t","type":"function","function":{"name":"mail","arguments":"{\"to\":\"args Zoe Doe\"}"}}]}}]}`
	quotedMessage = `{"id":"m","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"thought Zoe Doe","signature":"s"},
		{"type":"web_fetch_tool_result","tool_use_id":"s1","content":{"type":"web_fetch_result","url":"https://a.b/zoe_doe","content":{"type":"document","title":"Zoe Doe","source":{"type":"text","data":"of Zoe Doe"}}}},
		{"type":"text","text":"a MASKME","citations":[{"type":"char_location","cited_text":"Zoe Doe","document_title":"ZOE DOE"}]},
		{"type":"tool_use","id":"t","name":"mail","input":{"to":"args Zoe Doe"}}]}`
	quotedOutput = `[{"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"thought Zoe Doe"}]},
		{"type":"web_search_call","id":"w","action":{"type":"search","query":"args Zoe Doe","sources":[{"type":"url","url":"https://a.b/Zoe%20Doe"}]}},
		{"type":"file_search_call","id":"f","results":[{"file_id":"x","filename":"Zoe Doe.txt","text":"Zoe Doe"}]},
		{"type":"message","content":[{"type":"output_text","text":"a MASKME","logprobs":[{"token":"Zoe"}],"annotations":[{"type":"url_citation","title":"Zoe Doe","url":"https://a.b"}]}]},
		{"type":"function_call","call_id":"c","name":"mail","arguments":"{\"to\":\"args Zoe Doe\"}"}]`
)

// quotedEvents is quotedOutput as a stream.
func quotedEvents(t *testing.T) []string {
	t.Helper()
	events := []string{
		`{"type":"response.created","response":{"id":"r","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":3,"content_index":0,"delta":"a MASKME","logprobs":[{"token":"Zoe"}]}`,
		`{"type":"response.output_text.annotation.added","output_index":3,"content_index":0,"annotation_index":0,"annotation":{"type":"url_citation","title":"Zoe Doe","url":"https://a.b"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":4,"delta":"{\"to\":\"args Zo"}`,
		`{"type":"response.function_call_arguments.delta","output_index":4,"delta":"e Doe\"}"}`,
		`{"type":"response.function_call_arguments.done","output_index":4,"arguments":"{\"to\":\"args Zoe Doe\"}"}`,
	}
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(quotedOutput), &items); err != nil {
		t.Fatal(err)
	}
	for i, item := range items {
		b, _ := json.Marshal(map[string]any{"type": "response.output_item.done", "output_index": i, "item": item})
		events = append(events, string(b))
	}
	return append(events, `{"type":"response.completed","response":{"id":"r","output":`+quotedOutput+`}}`)
}

// checkQuotes checks got, an answer whose text was masked: of "Zoe Doe" it holds only what a tool was called with
// and what the model thought.
func checkQuotes(t *testing.T, got string) {
	t.Helper()
	left := strings.NewReplacer("args Zoe Doe", "", "thought Zoe Doe", "", "args Zo", "").Replace(got)
	if lower := strings.ToLower(left); strings.Contains(lower, "zoe") || strings.Contains(left, "MASKME") {
		t.Errorf("left in %s", left)
	}
	if !strings.Contains(got, "{NAME}") || !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, "args Zoe Doe") || !strings.Contains(got, "thought Zoe Doe") {
		t.Errorf("got %s", got)
	}
}

// What is masked in the text of an answer is masked in what it quotes, whole or in a stream. An answer that is not
// masked keeps them.
func TestMaskedAnswerQuotes(t *testing.T) {
	t.Parallel()
	for ct, answer := range map[hook.CallType]string{
		hook.CallTypeCompletion: quotedChat, hook.CallTypeAnthropicMessages: quotedMessage,
		hook.CallTypeResponses: `{"id":"r","output":` + quotedOutput + `}`,
	} {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			resp := jsonMap(t, answer)
			req := &hook.Request{CallType: ct, Model: "m"}
			if err := apiformat.GuardResponse(t.Context(), recordingGuard{marker(false)}, req, resp, guardrail.PostCall); err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(resp)
			checkQuotes(t, string(b))

			fine := strings.ReplaceAll(answer, "MASKME", "word")
			resp, before := jsonMap(t, fine), jsonMap(t, fine)
			if err := apiformat.GuardResponse(t.Context(), recordingGuard{marker(false)}, &hook.Request{CallType: ct, Masked: []string{"Zoe Doe"}}, resp, guardrail.PostCall); err != nil {
				t.Fatal(err)
			}
			b, _ = json.Marshal(resp)
			if want, _ := json.Marshal(before); string(b) != string(want) {
				t.Errorf("an answer that is not masked changed: %s", b)
			}
		})
	}
	for _, masks := range []bool{false, true} {
		s := streamOf(hook.CallTypeResponses, quotedEvents(t)...)
		if err := s.Guard(t.Context(), recordingGuard{marker(masks)}, &hook.Request{CallType: hook.CallTypeResponses}); err != nil {
			t.Fatal(err)
		}
		checkQuotes(t, strings.ReplaceAll(sent(s), `e Doe\"}"`, ""))
		b, _ := json.Marshal(s.Response)
		checkQuotes(t, string(b))

		message := jsonMap(t, quotedMessage)
		s = streamOf(hook.CallTypeAnthropicMessages, `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[]}}`, `{"type":"message_stop"}`)
		s.Response = message
		if err := s.Guard(t.Context(), recordingGuard{marker(masks)}, &hook.Request{CallType: hook.CallTypeAnthropicMessages}); err != nil {
			t.Fatal(err)
		}
		checkQuotes(t, sent(s))
	}
	s := &apiformat.Stream{Response: jsonMap(t, quotedChat)}
	if err := s.Guard(t.Context(), recordingGuard{marker(false)}, &hook.Request{CallType: hook.CallTypeCompletion}); err != nil {
		t.Fatal(err)
	}
	checkQuotes(t, sent(s))
}

// What only the API can read, and what names its things, reaches the client as it is. A common word that a masked one
// is but for its case stays too.
func TestMaskedAnswerKeepsOpaque(t *testing.T) {
	t.Parallel()
	req := &hook.Request{AnswerMasked: true, Masked: []string{"Will", "Zoe-7f3a"}}
	resp := jsonMap(t, `{"content":[
		{"type":"web_search_tool_result","tool_use_id":"Will","content":[{"type":"web_search_result","title":"Will","encrypted_content":"a+Will/","page_age":"will"}]},
		{"type":"web_fetch_tool_result","content":{"content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"a+Will/"}}}},
		{"type":"text","text":"x","citations":[{"type":"web_search_result_location","encrypted_index":"Will","title":"about ZOE 7F3A","cited_text":"it will"}]}]}`)
	want := jsonMap(t, `{"content":[
		{"type":"web_search_tool_result","tool_use_id":"Will","content":[{"type":"web_search_result","title":"[REDACTED]","encrypted_content":"a+Will/","page_age":"will"}]},
		{"type":"web_fetch_tool_result","content":{"content":{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"a+Will/"}}}},
		{"type":"text","text":"x","citations":[{"type":"web_search_result_location","encrypted_index":"Will","title":"about [REDACTED]","cited_text":"it will"}]}]}`)
	if apiformat.MaskUnread(req, resp, false); !reflect.DeepEqual(resp, want) {
		t.Errorf("got %v", resp)
	}
	// what a tool was called with is masked, but not what says which call it is
	req.Masked = []string{"search"}
	resp = jsonMap(t, `{"output":[{"type":"web_search_call","action":{"type":"search","query":"search"}}]}`)
	want = jsonMap(t, `{"output":[{"type":"web_search_call","action":{"type":"search","query":"[REDACTED]"}}]}`)
	if apiformat.MaskUnread(req, resp, true); !reflect.DeepEqual(resp, want) {
		t.Errorf("got %v", resp)
	}
}

// With the switch for them the arguments of the tool calls are masked too, in the deltas that split a word as well.
func TestMaskedToolArguments(t *testing.T) {
	t.Parallel()
	req := &hook.Request{AnswerMasked: true, Masked: []string{"Zoe Doe"}}
	for _, answer := range []string{quotedChat, quotedMessage, `{"output":` + quotedOutput + `}`} {
		resp := jsonMap(t, answer)
		if !apiformat.MaskUnread(req, resp, true) {
			t.Error("nothing changed")
		}
		b, _ := json.Marshal(resp)
		if got := string(b); strings.Contains(got, "args Zoe") || !strings.Contains(got, "args [REDACTED]") || !strings.Contains(got, "thought Zoe Doe") {
			t.Errorf("got %s", got)
		}
	}
	s := streamOf(hook.CallTypeResponses, quotedEvents(t)...)
	apiformat.MaskUnreadEvents(req, s, true)
	if got := sent(s); strings.Contains(got, "args Zo") || strings.Contains(got, "e Doe\\\"}") {
		t.Errorf("sent %s", got)
	}
	if got := deltas(t, s, "response.function_call_arguments.delta"); !slices.Equal(got, []string{`{"to":"args [REDACTED]"}`, ""}) {
		t.Errorf("deltas %q", got)
	}
}
