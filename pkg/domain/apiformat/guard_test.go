package apiformat_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

type fakeGuard struct {
	base  guardrail.Base
	seen  []guardrail.Inputs
	types []guardrail.InputType
	apply func(guardrail.Inputs) (guardrail.Inputs, error)
}

func (f *fakeGuard) Base() *guardrail.Base { return &f.base }

func (f *fakeGuard) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, it guardrail.InputType) (guardrail.Inputs, error) {
	f.seen = append(f.seen, in)
	f.types = append(f.types, it)
	return f.apply(in)
}

func upperAll(in guardrail.Inputs) (guardrail.Inputs, error) {
	out := in
	out.Texts = nil
	for _, t := range in.Texts {
		out.Texts = append(out.Texts, strings.ToUpper(t))
	}
	return out, nil
}

func TestGuardRequestMasks(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, Model: "m", Body: jsonMap(t,
		`{"system":"sys","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"url","url":"http://x/i.png"}}]}]}`)}
	if err := apiformat.GuardRequest(context.Background(), g, req, guardrail.PreCall); err != nil {
		t.Fatal(err)
	}
	if g.types[0] != guardrail.InputRequest || g.seen[0].Model != "m" || len(g.seen[0].Images) != 1 {
		t.Errorf("inputs: %+v %v", g.seen, g.types)
	}
	texts := apiformat.Texts(mustSlots(apiformat.RequestSlots(req.CallType, req.Body)))
	if strings.Join(texts, "|") != "SYS|HI" {
		t.Errorf("written back: %v", texts)
	}
	if len(req.AppliedGuardrails) != 1 {
		t.Errorf("applied guardrails: %v", req.AppliedGuardrails)
	}
}

func mustSlots(s []apiformat.Slot, _ []string) []apiformat.Slot { return s }

func TestGuardResponseMasks(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
	req := &hook.Request{CallType: hook.CallTypeResponses}
	resp := jsonMap(t, `{"output":[{"type":"message","content":[{"type":"output_text","text":"secret"}]}]}`)
	if err := apiformat.GuardResponse(context.Background(), g, req, resp, guardrail.PostCall); err != nil {
		t.Fatal(err)
	}
	if g.types[0] != guardrail.InputResponse {
		t.Errorf("input type %v", g.types[0])
	}
	if got := apiformat.ResponseSlots(req.CallType, resp)[0].Text; got != "SECRET" {
		t.Errorf("written back: %q", got)
	}
}

func TestGuardNothingToCheck(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
	req := &hook.Request{CallType: hook.CallTypeResponses, Body: map[string]any{"model": "m"}}
	if err := apiformat.GuardRequest(context.Background(), g, req, guardrail.PreCall); err != nil {
		t.Fatal(err)
	}
	if len(g.seen) != 0 {
		t.Errorf("guardrail called without texts: %+v", g.seen)
	}
}

func TestGuardBlockPassesThrough(t *testing.T) {
	t.Parallel()
	block := &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "no"}}
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: func(guardrail.Inputs) (guardrail.Inputs, error) { return guardrail.Inputs{}, block }}
	req := &hook.Request{CallType: hook.CallTypeResponses, Body: map[string]any{"input": "hi"}}
	if err := apiformat.GuardRequest(context.Background(), g, req, guardrail.PreCall); !guardrail.IsBlock(err) {
		t.Errorf("err = %v", err)
	}
	if req.Body["input"] != "hi" {
		t.Errorf("body changed on a block: %v", req.Body)
	}
}

// A guardrail that returns a different number of texts cannot be written back: fail closed.
func TestGuardMisalignedTexts(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
		return guardrail.Inputs{Texts: []string{"a", "b"}}, nil
	}}
	req := &hook.Request{CallType: hook.CallTypeResponses, Body: map[string]any{"input": "hi"}}
	err := apiformat.GuardRequest(context.Background(), g, req, guardrail.PreCall)
	var svc *hook.ServiceError
	if !errors.As(err, &svc) || svc.StatusCode != 500 {
		t.Errorf("err = %v", err)
	}
	if req.Body["input"] != "hi" {
		t.Errorf("body changed: %v", req.Body)
	}
}

// During the call, a Messages request's messages are checked first, then its system prompt, then its
// tool results; before the call in the order of the request.
func TestGuardRequestOrder(t *testing.T) {
	t.Parallel()
	body := `{"system":"sys","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"res"},{"type":"text","text":"hi"}]}]}`
	for event, want := range map[guardrail.EventHook]string{guardrail.PreCall: "sys|res|hi", guardrail.DuringCall: "hi|sys|res"} {
		g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
		req := &hook.Request{CallType: hook.CallTypeAnthropicMessages, Body: jsonMap(t, body)}
		if err := apiformat.GuardRequest(context.Background(), g, req, event); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(g.seen[0].Texts, "|"); got != want {
			t.Errorf("%s: %s, want %s", event, got, want)
		}
		if got := strings.Join(apiformat.Texts(mustSlots(apiformat.RequestSlots(req.CallType, req.Body))), "|"); got != "SYS|RES|HI" {
			t.Errorf("%s: written back %s", event, got)
		}
	}
}

// A Messages answer's web searches (queries, titles and addresses) are checked before its text and the
// results of its MCP tools.
func TestGuardWebSearch(t *testing.T) {
	t.Parallel()
	g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
	req := &hook.Request{CallType: hook.CallTypeAnthropicMessages}
	resp := jsonMap(t, `{"content":[{"type":"text","text":"a"},{"type":"mcp_tool_result","content":[{"type":"text","text":"m"}]},`+
		`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"q"}},`+
		`{"type":"web_search_tool_result","content":[{"type":"web_search_result","title":"t","url":"u","encrypted_content":"e"}]},`+
		`{"type":"tool_use","id":"toolu_1","name":"f","input":{"query":"arg"}}]}`)
	if err := apiformat.GuardResponse(context.Background(), g, req, resp, guardrail.PostCall); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(g.seen[0].Texts, "|"); got != "q|t|u|a|m" {
		t.Errorf("checked %s", got)
	}
	out, _ := json.Marshal(resp)
	for _, want := range []string{`"query":"Q"`, `"title":"T","type":"web_search_result","url":"U"`, `"text":"A"`, `"text":"M"`, `"query":"arg"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %s in %s", want, out)
		}
	}
}

// An answer that only calls tools has nothing to check, but the run is recorded; an empty one has none.
func TestGuardToolCalls(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ct   hook.CallType
		resp string
		runs int
	}{
		{hook.CallTypeCompletion, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c"}]}}]}`, 1},
		{hook.CallTypeResponses, `{"output":[{"type":"function_call","name":"f"}]}`, 1},
		{hook.CallTypeAnthropicMessages, `{"content":[{"type":"tool_use","id":"toolu_1","input":{}}]}`, 1},
		{hook.CallTypeAnthropicMessages, `{"content":[]}`, 0},
	} {
		g := &fakeGuard{base: guardrail.Base{Name: "g"}, apply: upperAll}
		req := &hook.Request{CallType: c.ct}
		if err := apiformat.GuardResponse(context.Background(), g, req, jsonMap(t, c.resp), guardrail.PostCall); err != nil {
			t.Fatal(err)
		}
		if len(req.GuardrailInformation) != c.runs || len(req.AppliedGuardrails) != 1 {
			t.Errorf("%s: %d runs, applied %v", c.resp, len(req.GuardrailInformation), req.AppliedGuardrails)
		}
	}
}

// Empty texts are checked in their place. Masked texts that do not match those checked cannot be put back:
// the request is refused before the call, and left alone during it, which sent it as it was.
func TestGuardRequestMasksInPlace(t *testing.T) {
	t.Parallel()
	dropEmpty := func(in guardrail.Inputs) (guardrail.Inputs, error) {
		out, _ := upperAll(in)
		out.Texts = slices.DeleteFunc(out.Texts, func(s string) bool { return s == "" })
		return out, nil
	}
	for _, c := range []struct {
		name  string
		event guardrail.EventHook
		apply func(guardrail.Inputs) (guardrail.Inputs, error)
		want  string
		err   bool
	}{
		{"in place", guardrail.PreCall, upperAll, "|HI", false},
		{"misaligned", guardrail.PreCall, dropEmpty, "|hi", true},
		{"misaligned during the call", guardrail.DuringCall, dropEmpty, "|hi", false},
	} {
		req := &hook.Request{CallType: hook.CallTypeCompletion, Body: jsonMap(t, `{"messages":[{"role":"user","content":""},{"role":"user","content":"hi"}]}`)}
		err := apiformat.GuardRequest(t.Context(), &fakeGuard{base: guardrail.Base{Name: "g"}, apply: c.apply}, req, c.event)
		se, _ := errors.AsType[*hook.ServiceError](err)
		if (err != nil) != c.err || c.err && (se == nil || se.StatusCode != 500 || se.Class != apiformat.ClassUnappliableRewrite) {
			t.Errorf("%s: err %v", c.name, err)
		}
		if got := strings.Join(apiformat.Texts(mustSlots(apiformat.RequestSlots(req.CallType, req.Body))), "|"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The logprobs beside a masked text would name the tokens of the original.
func TestMaskedTextHasNoLogprobs(t *testing.T) {
	t.Parallel()
	for ct, bodies := range map[hook.CallType][2]string{
		hook.CallTypeCompletion: {
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"a MASKME"},"logprobs":{"content":[{"token":"MASKME"}]}},{"index":1,"message":{"role":"assistant","content":"b"},"logprobs":{"content":[{"token":"b"}]}}]}`,
			`{"choices":[{"index":0,"message":{"role":"assistant","content":"a {NAME}"},"logprobs":null},{"index":1,"message":{"role":"assistant","content":"b"},"logprobs":{"content":[{"token":"b"}]}}]}`,
		},
		hook.CallTypeResponses: {
			`{"output":[{"type":"message","content":[{"type":"output_text","text":"a MASKME","logprobs":[{"token":"MASKME"}]},{"type":"output_text","text":"b","logprobs":[{"token":"b"}]}]}]}`,
			`{"output":[{"type":"message","content":[{"type":"output_text","text":"a {NAME}","logprobs":[]},{"type":"output_text","text":"b","logprobs":[{"token":"b"}]}]}]}`,
		},
	} {
		resp := jsonMap(t, bodies[0])
		if err := apiformat.GuardResponse(context.Background(), marker(false), &hook.Request{CallType: ct}, resp, guardrail.PostCall); err != nil {
			t.Fatal(err)
		}
		if want := jsonMap(t, bodies[1]); !reflect.DeepEqual(resp, want) {
			t.Errorf("%s: %v, want %v", ct, resp, want)
		}
	}
}
