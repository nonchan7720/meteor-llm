package bedrock_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/responsecache"
)

// The texts Bedrock is asked about are LiteLLM's: the name, and each value with its key. What it masked is
// written into the arguments, which keep their form and what was not masked.
func TestToolCallTexts(t *testing.T) {
	t.Parallel()
	nested := func(n int) string { return strings.Repeat("[", n) + "1" + strings.Repeat("]", n) }
	for _, c := range []struct {
		arguments any
		want      string
		masked    any
	}{
		{`{"b":"x MASKME","a":[1,2.50,true,null,"",{"k":"v"}],"o":{"z":"MASKME","n":5}}`, "f|b: x MASKME|a|1|2.50|k: v|o|z: MASKME|n: 5",
			`{"b": "x {NAME}", "a": [1, 2.50, true, null, "", {"k": "v"}], "o": {"z": "{NAME}", "n": 5}}`},
		{`{"a":"x","a":"MASKME é"}`, "f|a: x|a: MASKME é", `{"a": "x", "a": "{NAME} é"}`},
		{`"MASKME"`, "f|MASKME", `"{NAME}"`}, {`not json MASKME`, "f|not json MASKME", `not json {NAME}`}, {`{"a":1} MASKME`, `f|{"a":1} MASKME`, `{"a":1} {NAME}`},
		{`5`, "f|5", nil}, {``, "f", nil}, {`{}`, "f", nil}, {nil, "f", nil}, {nested(100), "f|1", nil},
		{map[string]any{"b": "MASKME", "a": json.Number("1.50")}, "f|a: 1.5|b: MASKME", map[string]any{"b": "{NAME}", "a": json.Number("1.50")}},
		{[]any{"MASKME", 2.0}, "f|MASKME|2.0", []any{"{NAME}", 2.0}},
	} {
		url, calls := maskingBedrock(t)
		out, err := newGuardrail(t, url, nil).ApplyGuardrail(t.Context(), guardrail.Inputs{ToolCalls: []guardrail.ToolCall{{Name: "f", Arguments: c.arguments}}}, &hook.Request{}, guardrail.InputRequest)
		if seen := calls(); err != nil || !slices.Equal(seen, []string{c.want}) {
			t.Errorf("%v: %v, calls %q", c.arguments, err, seen)
			continue
		}
		want := guardrail.ToolCall{Name: "f", Arguments: c.arguments}
		if c.masked != nil {
			want.Arguments, want.Masked = c.masked, true
		}
		if got := fmt.Sprintf("%#v", out.ToolCalls[0]); got != fmt.Sprintf("%#v", want) {
			t.Errorf("%v: got %s", c.arguments, got)
		}
	}
	// a word in the name of a tool or of an argument cannot be masked, nor can an answer's call
	for _, c := range []struct {
		call      guardrail.ToolCall
		inputType guardrail.InputType
	}{
		{guardrail.ToolCall{Name: "MASKME"}, guardrail.InputRequest}, {guardrail.ToolCall{Name: "f", Arguments: `{"MASKME":"v"}`}, guardrail.InputRequest},
		{guardrail.ToolCall{Name: "f", Arguments: `{"MASKME":{}}`}, guardrail.InputRequest}, {guardrail.ToolCall{Name: "f", Arguments: `{"a":"MASKME"}`}, guardrail.InputResponse},
		{guardrail.ToolCall{Name: "f", Arguments: nested(101)}, guardrail.InputRequest}, {guardrail.ToolCall{Name: "f", Arguments: `{"a":"BLOCKME"}`}, guardrail.InputRequest},
	} {
		url, _ := maskingBedrock(t)
		req := &hook.Request{}
		_, err := guardrail.Apply(t.Context(), newGuardrail(t, url, nil), guardrail.Inputs{Texts: []string{"hi"}, ToolCalls: []guardrail.ToolCall{c.call}}, req, c.inputType, guardrail.PreCall)
		if !guardrail.IsBlock(err) || len(req.GuardrailInformation) != 1 || req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailIntervened {
			t.Errorf("%.60v: %v, logged %d", c.call, err, len(req.GuardrailInformation))
		}
		if block, ok := errors.AsType[*hook.HTTPError](err); ok && strings.Contains(fmt.Sprint(block.Detail), "MASKME") {
			t.Errorf("the error tells what was masked: %v", block.Detail)
		}
	}
}

// A call of a tool that is refused, as its mask cannot be written back, is told neither to the client nor to a log.
func TestRefusedToolCallIsNotTold(t *testing.T) {
	t.Parallel()
	for _, soft := range []bool{false, true} {
		url, _ := maskingBedrock(t)
		req := &hook.Request{}
		in := guardrail.Inputs{ToolCalls: []guardrail.ToolCall{{Name: "f", Arguments: `{"to":"MASKME","text":"the rest of it"}`}, {Name: "g", Arguments: `{"b":"another call"}`}}}
		_, err := guardrail.Apply(t.Context(), newGuardrail(t, url, map[string]any{"disable_exception_on_block": soft}), in, req, guardrail.InputResponse, guardrail.PostCall)
		if err == nil || len(req.GuardrailInformation) != 1 {
			t.Fatalf("%v, logged %v", err, req.GuardrailInformation)
		}
		logged := req.GuardrailInformation[0].GuardrailResponse
		told := fmt.Sprint(err, logged)
		if block, ok := errors.AsType[*hook.HTTPError](err); ok {
			told += fmt.Sprint(block.Detail)
		}
		for _, text := range []string{"MASKME", "{NAME}", "the rest", "another call"} {
			if strings.Contains(told, text) {
				t.Errorf("%q is told: %s", text, told)
			}
		}
		response, _ := logged.(map[string]any)
		for _, name := range []string{"output", "outputs"} {
			if got := fmt.Sprint(response[name]); strings.Count(got, "[blocked by guardrail]") != 5 {
				t.Errorf("logged %s %s", name, got)
			}
		}
		if !guardrail.IsBlock(err) || strings.Count(told, "[blocked by guardrail]") < 3 {
			t.Errorf("told %s", told)
		}
	}
}

// Of a session's calls only the new ones are checked, as with its texts.
func TestToolCallsOnlyNew(t *testing.T) {
	t.Parallel()
	url, calls := maskingBedrock(t)
	g := newGuardrail(t, url, nil)
	g.Base().Scanned = guardrail.NewScannedTexts(responsecache.NewMemory(time.Hour), time.Hour, "g")
	one, two, masked := guardrail.ToolCall{Name: "one"}, guardrail.ToolCall{Name: "two"}, guardrail.ToolCall{Name: "m", Arguments: `{"a":"MASKME"}`}
	for _, step := range []struct {
		calls []guardrail.ToolCall
		want  []string
	}{
		{[]guardrail.ToolCall{one}, []string{"one"}}, {[]guardrail.ToolCall{one, two}, []string{"two"}}, {[]guardrail.ToolCall{two, one}, nil},
		{[]guardrail.ToolCall{one, masked}, []string{"m|a: MASKME"}}, {[]guardrail.ToolCall{one, masked}, []string{"m|a: MASKME"}},
	} {
		req := &hook.Request{Body: map[string]any{"litellm_session_id": "s"}}
		out, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{ToolCalls: step.calls}, req, guardrail.InputRequest, guardrail.PreCall)
		if seen := calls(); err != nil || !slices.Equal(seen, step.want) || strings.Contains(fmt.Sprint(out.ToolCalls), "MASKME") {
			t.Errorf("%v: calls %v, %v, %v", step.calls, seen, out.ToolCalls, err)
		}
	}
}

// Each tool has its descriptions checked in a call of its own. One nested too deeply is refused.
func TestToolDescriptions(t *testing.T) {
	t.Parallel()
	url, calls := maskingBedrock(t)
	g := newGuardrail(t, url, nil)
	run := func(event guardrail.EventHook, tools ...guardrail.ToolTexts) (guardrail.Inputs, *hook.Request, error) {
		req := &hook.Request{}
		out, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: []string{"hi"}, Tools: tools}, req, guardrail.InputRequest, event)
		return out, req, err
	}
	first, second := guardrail.ToolTexts{Texts: []string{"d MASKME", "p"}}, guardrail.ToolTexts{Texts: []string{"q"}}
	for _, event := range []guardrail.EventHook{guardrail.PreCall, guardrail.LoggingOnly} {
		out, req, err := run(event, first, second)
		seen := calls()
		slices.Sort(seen)
		if err != nil || !slices.Equal(out.Tools[0].Texts, []string{"d {NAME}", "p"}) || !slices.Equal(seen, []string{"d MASKME|p", "hi", "q"}) || len(req.GuardrailInformation) != 3 {
			t.Errorf("%s: %v, %v, calls %q, logged %d", event, out.Tools, err, seen, len(req.GuardrailInformation))
		}
	}
	_, _, err := run(guardrail.PreCall, guardrail.ToolTexts{Texts: []string{"BLOCKME"}})
	if seen := calls(); !guardrail.IsBlock(err) || len(seen) != 1 {
		t.Errorf("blocked: %v, calls %v", err, seen)
	}
	if _, _, err := run(guardrail.PreCall, second, guardrail.ToolTexts{TooDeep: true}); !guardrail.IsBlock(err) || !strings.Contains(err.Error(), "nesting depth") {
		t.Errorf("too deep: %v", err)
	}
	// a log has the rest checked though a call does not pass
	calls()
	in := guardrail.Inputs{Texts: []string{"hi"}, ToolCalls: []guardrail.ToolCall{{Name: "BLOCKME"}}, Tools: []guardrail.ToolTexts{second}}
	_, err = guardrail.Apply(t.Context(), g, in, &hook.Request{}, guardrail.InputRequest, guardrail.LoggingOnly)
	if seen := calls(); !guardrail.IsBlock(err) || !slices.Equal(seen, []string{"BLOCKME", "hi", "q"}) {
		t.Errorf("logged: %v, calls %v", err, seen)
	}
}
