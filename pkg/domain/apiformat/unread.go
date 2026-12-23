package apiformat

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/mask"
)

// maskToolArguments is whether the client of a masked answer gets the arguments of its tool calls masked too.
const maskToolArguments = false

// unreadMask takes what the guardrails masked of a call out of what no guardrail reads of its answer: a client would
// get there what is masked in the text. What the model thought is left as it is.
type unreadMask struct {
	mask *mask.Mask
	// answered is whether the answer was masked: one that was not is left as it is
	answered bool
	// arguments is whether the arguments of tool calls are masked too
	arguments bool
}

func unreadOf(req *hook.Request, arguments bool) unreadMask {
	return unreadMask{mask.Client(req.Masked), req.AnswerMasked, arguments}
}

// quoteFields are what an answer quotes: the sources of its text, and what the searches it is of found.
var quoteFields = map[string]bool{
	"annotations": true, "annotation": true, "citations": true, "citation": true, "sources": true,
	"search_results": true, "web_search_results": true, "tool_results": true,
}

// argumentFields are what a model calls a tool with.
var argumentFields = map[string]bool{"arguments": true, "input": true, "code": true, "queries": true}

// answerObjects are the fields of an answer, or of an event of one, that hold the objects of it.
var answerObjects = map[string]bool{
	"response": true, "choices": true, "message": true, "delta": true, "content": true, "output": true, "item": true, "part": true,
	"content_block": true, "provider_specific_fields": true, "tool_calls": true, "function": true, "function_call": true,
	"custom": true, "action": true,
}

// in masks v, an answer or an event of one, in place, and reports whether anything changed.
func (u unreadMask) in(v any) bool {
	if !u.answered {
		return false
	}
	changed := mask.DropLogprobs(v)
	return u.fields(v) || changed
}

func (u unreadMask) fields(v any) bool {
	changed := false
	switch n := v.(type) {
	case map[string]any:
		t, _ := n["type"].(string)
		if t == "reasoning" || t == "thinking" || t == "redacted_thinking" {
			return false
		}
		for _, name := range slices.Sorted(maps.Keys(n)) {
			switch {
			case quoteFields[name] || toolResult(t, name):
				changed = replace(n, name, u.mask.Value(n[name])) || changed
			case u.arguments && name == "action":
				// an object of the API, of what a tool that the provider runs was called with
				changed = replace(n, name, u.mask.Value(n[name])) || changed
			case u.arguments && argumentFields[name]:
				changed = replace(n, name, u.mask.Free(n[name])) || changed
			case answerObjects[name]:
				changed = u.fields(n[name]) || changed
			}
		}
	case []any:
		for _, child := range n {
			changed = u.fields(child) || changed
		}
	}
	return changed
}

// toolResult is whether the field name of an object of the type t is what a tool that the provider ran put out.
func toolResult(t, name string) bool {
	return strings.HasSuffix(t, "_tool_result") && name == "content" ||
		(strings.HasSuffix(t, "_call") || strings.HasSuffix(t, "_call_output")) && slices.Contains(toolFields, name)
}

func replace(m map[string]any, name string, v any) bool {
	if reflect.DeepEqual(m[name], v) {
		return false
	}
	m[name] = v
	return true
}

// maskUnread masks what no guardrail reads of the events (see unreadMask), and of streamed, the answer they carry when
// none has it whole.
func (rs *responsesStream) maskUnread(u unreadMask, streamed map[string]any) {
	for i, ev := range rs.parsed {
		if ev != nil {
			rs.changed[i] = u.in(ev) || rs.changed[i]
		}
	}
	if streamed != nil {
		u.in(streamed)
	}
	if u.answered && u.arguments {
		rs.maskArguments(u.mask)
	}
}

// maskArguments masks the arguments of the tool calls in the deltas of the events, which may split a word: the
// first delta of a call says all of them, and the others nothing.
func (rs *responsesStream) maskArguments(m *mask.Mask) {
	type call struct {
		output int
		typ    string
	}
	seen := map[call]bool{}
	for i, ev := range rs.parsed {
		typ, _ := ev["type"].(string)
		if typ == "response.created" {
			clear(seen)
		}
		if c := (call{index(ev["output_index"]), typ}); argumentDeltas[typ] && !seen[c] {
			seen[c] = true
			rs.maskDeltas(m, i)
		}
	}
}

// argumentDeltas are the events with a part of a tool call's arguments.
var argumentDeltas = map[string]bool{
	"response.function_call_arguments.delta": true, "response.mcp_call_arguments.delta": true,
	"response.custom_tool_call_input.delta": true, "response.code_interpreter_call_code.delta": true,
}

// maskDeltas masks the deltas of the call whose first is at first.
func (rs *responsesStream) maskDeltas(m *mask.Mask, first int) {
	typ, output := rs.parsed[first]["type"], index(rs.parsed[first]["output_index"])
	var all strings.Builder
	var at []int
	for i := first; i < len(rs.parsed) && rs.parsed[i]["type"] != "response.created"; i++ {
		if ev := rs.parsed[i]; ev["type"] == typ && index(ev["output_index"]) == output {
			delta, _ := ev["delta"].(string)
			all.WriteString(delta)
			at = append(at, i)
		}
	}
	next := m.Free(all.String())
	if next == all.String() {
		return
	}
	for _, i := range at {
		rs.parsed[i]["delta"], rs.changed[i] = next, true
		next = ""
	}
}
