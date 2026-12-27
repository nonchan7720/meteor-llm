package apiformat_test

import (
	"context"
	"errors"
	"reflect"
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
