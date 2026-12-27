package apiformat

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/mask"
)

// unreadMask takes what the guardrails masked of a call out of what no guardrail reads of its answer: a client would
// get there what is masked in the text. What the model thought is left as it is.
type unreadMask struct {
	mask *mask.Mask
	// answered is whether the answer was masked: one that was not is left as it is
	answered bool
	// declared are the names of the fields that the request's tools are called with
	declared map[string]bool
}

func unreadOf(req *hook.Request) unreadMask {
	u := unreadMask{mask.Client(req.Masked), req.AnswerMasked, map[string]bool{}}
	if u.answered {
		declaredIn(req.Body["tools"], u.declared)
		declaredIn(req.Body["functions"], u.declared)
	}
	return u
}

// declaredIn adds the names of the properties of the schemas in v to declared.
func declaredIn(v any, declared map[string]bool) {
	switch n := v.(type) {
	case map[string]any:
		for name, child := range n {
			if properties, ok := child.(map[string]any); ok && name == "properties" {
				for property := range properties {
					declared[property] = true
				}
			}
			declaredIn(child, declared)
		}
	case []any:
		for _, child := range n {
			declaredIn(child, declared)
		}
	}
}

// quoteFields are what an answer quotes: the sources of its text, and what the searches it is of found.
var quoteFields = map[string]bool{
	"annotations": true, "annotation": true, "citations": true, "citation": true, "sources": true,
	"search_results": true, "web_search_results": true, "tool_results": true,
}

// toolArgument is whether the field name of an object of the type t is what a model calls a tool with.
func toolArgument(t, name string) bool {
	switch name {
	case "arguments", "input", "queries", "revised_prompt":
		return true
	case "code":
		return strings.Contains(t, "code_interpreter")
	case "command":
		return strings.HasPrefix(t, "response.shell_call_command.")
	case "diff":
		return strings.HasPrefix(t, "response.apply_patch_call_operation_diff.")
	}
	return false
}

// toolActions are what a model calls a tool of the API with: objects of the API, one or a list.
var toolActions = map[string]bool{"action": true, "actions": true, "operation": true}

// answerObjects are the fields of an answer, or of an event of one, that hold the objects of it.
var answerObjects = map[string]bool{
	"response": true, "choices": true, "message": true, "delta": true, "content": true, "output": true, "item": true, "part": true,
	"content_block": true, "provider_specific_fields": true, "tool_calls": true, "function": true, "function_call": true,
	"custom": true,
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
			case quoteFields[name] || toolActions[name] || toolResult(t, name):
				changed = replace(n, name, u.mask.Value(n[name])) || changed
			case toolArgument(t, name):
				changed = replace(n, name, u.mask.Arguments(n[name], u.declared)) || changed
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
		t == "response.shell_call_output_content.done" && name == "output" ||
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
	if u.answered {
		rs.maskDeltas(u)
	}
}

// toolDeltas are the events with a part of what a tool is called with, and of what a command put out.
var toolDeltas = map[string]bool{
	"response.function_call_arguments.delta": true, "response.mcp_call_arguments.delta": true,
	"response.custom_tool_call_input.delta": true, "response.code_interpreter_call_code.delta": true,
	"response.shell_call_command.delta": true, "response.apply_patch_call_operation_diff.delta": true,
	"response.shell_call_output_content.delta": true,
}

// deltaPart is a text that the deltas of a stream have in parts.
type deltaPart struct {
	typ             string
	output, command int
	// item is the id of its item, when the stream does not count them
	item string
	// name is the field of the delta that has it, of one with several
	name string
}

// maskDeltas masks the texts of the toolDeltas, which may split a word: the first delta of a text says all of it,
// and the others nothing.
func (rs *responsesStream) maskDeltas(u unreadMask) {
	type field struct {
		event int
		of    map[string]any
		name  string
	}
	parts := map[deltaPart][]field{}
	flush := func() {
		for _, fields := range parts {
			var all strings.Builder
			for _, f := range fields {
				text, _ := f.of[f.name].(string)
				all.WriteString(text)
			}
			next := u.mask.Arguments(all.String(), u.declared)
			if next == all.String() {
				continue
			}
			for _, f := range fields {
				f.of[f.name], rs.changed[f.event] = next, true
				next = ""
			}
		}
		clear(parts)
	}
	for i, ev := range rs.parsed {
		typ, _ := ev["type"].(string)
		if typ == "response.created" {
			// another answer, of the same stream
			flush()
		}
		if !toolDeltas[typ] {
			continue
		}
		part := deltaPart{typ, index(ev["output_index"]), index(ev["command_index"]), "", "delta"}
		if part.output < 0 {
			part.item, _ = ev["item_id"].(string)
		}
		if _, ok := ev["delta"].(string); ok {
			parts[part] = append(parts[part], field{i, ev, "delta"})
			continue
		}
		delta, _ := ev["delta"].(map[string]any)
		for name := range delta {
			if _, ok := delta[name].(string); ok {
				part.name = name
				parts[part] = append(parts[part], field{i, delta, name})
			}
		}
	}
	flush()
}
