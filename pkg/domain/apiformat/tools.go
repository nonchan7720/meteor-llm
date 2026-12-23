package apiformat

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// callSlot is a call of a tool in a request or an answer, and where to write its arguments back: Set is false
// when the place cannot hold them, and nil where they are never rewritten.
type callSlot struct {
	guardrail.ToolCall
	Set func(arguments any) bool
}

// callsOf are the calls of slots.
func callsOf(slots []callSlot) []guardrail.ToolCall {
	if len(slots) == 0 {
		return nil
	}
	out := make([]guardrail.ToolCall, len(slots))
	for i, s := range slots {
		out[i] = s.ToolCall
	}
	return out
}

// toolSlots are the texts of tools that a guardrail checks.
type toolSlots struct {
	calls []callSlot
	// tools are the descriptions of each tool, and descriptions their slots.
	tools        []guardrail.ToolTexts
	descriptions [][]Slot
}

// checkedTools are the texts of tools in body that g checks on event.
func checkedTools(g guardrail.Guardrail, callType hook.CallType, body map[string]any, event guardrail.EventHook) toolSlots {
	var out toolSlots
	base := g.Base()
	if event == guardrail.DuringCall {
		return out
	}
	if base.Tools.Calls {
		out.calls = requestCalls(callType, body, base.Scope)
	}
	if base.Tools.Descriptions {
		out.tools, out.descriptions = toolDescriptions(body)
	}
	return out
}

func (t toolSlots) any() bool { return len(t.calls) > 0 || len(t.tools) > 0 }

// write writes what a guardrail made of t, in out, back. It is false when that is not possible.
func (t toolSlots) write(out guardrail.Inputs) bool {
	if len(out.ToolCalls) != len(t.calls) || len(out.Tools) != len(t.tools) {
		return false
	}
	for i, slots := range t.descriptions {
		if !t.tools[i].TooDeep && len(out.Tools[i].Texts) != len(slots) {
			return false
		}
		for j, slot := range slots {
			if v := out.Tools[i].Texts[j]; v != slot.Text {
				slot.Set(v)
			}
		}
	}
	for i, call := range out.ToolCalls {
		if call.Masked && (t.calls[i].Set == nil || !t.calls[i].Set(call.Arguments)) {
			return false
		}
	}
	return true
}

// changed is whether a guardrail masked something of t in out.
func (t toolSlots) changed(out guardrail.Inputs) bool {
	return slices.ContainsFunc(out.ToolCalls, func(c guardrail.ToolCall) bool { return c.Masked }) ||
		!slices.EqualFunc(t.tools, out.Tools, func(a, b guardrail.ToolTexts) bool { return slices.Equal(a.Texts, b.Texts) })
}

// setField writes arguments into m[key].
func setField(m map[string]any, key string) func(any) bool {
	return func(v any) bool { m[key] = v; return true }
}

// setText is setField for a place that takes a text alone.
func setText(m map[string]any, key string) func(any) bool {
	return func(v any) bool {
		text, ok := v.(string)
		if ok {
			m[key] = text
		}
		return ok
	}
}

// requestCalls are the calls of tools in the history of a request, as LiteLLM finds them. Settings that leave
// out texts leave out none of them but those of a message that is left out as a whole.
func requestCalls(callType hook.CallType, body map[string]any, s guardrail.Scope) []callSlot {
	var out []callSlot
	switch callType {
	case hook.CallTypeCompletion:
		return chatRequestCalls(asList(body["messages"]), s)
	case hook.CallTypeAnthropicMessages:
		for _, m := range asList(body["messages"]) {
			msg, _ := asMap(m)
			role, _ := msg["role"].(string)
			if role == "system" || s.SkipTool && strings.EqualFold(role, "tool") {
				continue
			}
			for _, b := range asList(msg["content"]) {
				block, _ := asMap(b)
				_, hasID := block["id"].(string)
				_, hasName := block["name"].(string)
				if _, hasInput := asMap(block["input"]); hasID && hasName && hasInput {
					out = append(out, messagesCalls(block)...)
				}
			}
		}
	case hook.CallTypeResponses:
		for _, it := range asList(body["input"]) {
			switch item, _ := asMap(it); item["type"] {
			case "function_call", "custom_tool_call":
				out = append(out, responsesCallSlots(item)...)
			}
		}
	}
	return out
}

func chatRequestCalls(messages []any, s guardrail.Scope) []callSlot {
	var called, byServer, byFunction []callSlot
	for _, m := range messages {
		msg, _ := asMap(m)
		role, _ := msg["role"].(string)
		skipped := s.SkipSystem && strings.EqualFold(role, "system") || s.SkipTool && strings.EqualFold(role, "tool")
		c, srv, f := chatCalls(msg)
		if !skipped {
			called, byServer = append(called, c...), append(byServer, srv...)
		}
		byFunction = append(byFunction, f...)
	}
	return slices.Concat(called, byServer, byFunction)
}

// chatCalls are the calls of a chat message: its tool_calls, those a provider ran itself, and the
// function_call that clients sent before tools.
func chatCalls(msg map[string]any) (called, byServer, byFunction []callSlot) {
	for _, c := range asList(msg["tool_calls"]) {
		if call, ok := asMap(c); ok {
			called = append(called, chatCall(call))
		}
	}
	provider, _ := asMap(msg["provider_specific_fields"])
	for _, c := range asList(provider["server_tool_calls"]) {
		if call, ok := asMap(c); ok {
			byServer = append(byServer, chatCall(call))
		}
	}
	if f, ok := asMap(msg["function_call"]); ok && len(f) > 0 {
		byFunction = append(byFunction, chatCall(map[string]any{"function": f}))
	}
	return called, byServer, byFunction
}

// chatCall reads a call as LiteLLM's tool_call_text does, whichever kind it is of.
func chatCall(call map[string]any) callSlot {
	source := call
	for _, wrapper := range []string{"function", "custom"} {
		if inner, ok := asMap(call[wrapper]); ok && len(inner) > 0 {
			source = inner
			break
		}
	}
	name, _ := source["name"].(string)
	for _, field := range []string{"arguments", "input", "args"} {
		if v := source[field]; v != nil {
			return callSlot{guardrail.ToolCall{Name: name, Arguments: v}, setField(source, field)}
		}
	}
	return callSlot{ToolCall: guardrail.ToolCall{Name: name}}
}

// messagesCalls is the call of a tool_use or mcp_tool_use block. The query of a server_tool_use is a text of
// the message (see webSearchSlots).
func messagesCalls(block map[string]any) []callSlot {
	if block["type"] != "tool_use" && block["type"] != "mcp_tool_use" {
		return nil
	}
	name, _ := block["name"].(string)
	return []callSlot{{guardrail.ToolCall{Name: name, Arguments: block["input"]}, setField(block, "input")}}
}

// serverCalls are the calls of the tools Anthropic ran itself for a Messages answer, such as a search or code.
func serverCalls(resp map[string]any) []callSlot {
	var out []callSlot
	for _, b := range asList(resp["content"]) {
		if block, _ := asMap(b); block["type"] == "server_tool_use" {
			name, _ := block["name"].(string)
			out = append(out, callSlot{ToolCall: guardrail.ToolCall{Name: name, Arguments: block["input"]}})
		}
	}
	return out
}

// responsesCallSlots is the call of an item of a Responses request or answer.
func responsesCallSlots(item map[string]any) []callSlot {
	name, _ := item["name"].(string)
	arguments := func(key string) callSlot {
		if v := item[key]; v != nil {
			return callSlot{guardrail.ToolCall{Name: name, Arguments: v}, setText(item, key)}
		}
		return callSlot{ToolCall: guardrail.ToolCall{Name: name}}
	}
	switch item["type"] {
	case "function_call":
		return []callSlot{arguments("arguments")}
	case "custom_tool_call":
		if name == "" {
			name = "custom_tool"
		}
		return []callSlot{arguments("input")}
	case "tool_search_call":
		name = "tool_search"
		return []callSlot{arguments("arguments")}
	case "web_search_call":
		return hostedCall(item)
	}
	return nil
}

// hostedCall is the search or the page of a web_search_call that a Claude or Gemini model made, which OpenAI's
// own are not taken for.
func hostedCall(item map[string]any) []callSlot {
	id, _ := item["id"].(string)
	if !strings.HasPrefix(id, "ws_srvtoolu_") && !strings.HasPrefix(id, "ws_gsearch_") {
		return nil
	}
	action, _ := asMap(item["action"])
	for typ, of := range map[string][2]string{"search": {"web_search", "query"}, "open_page": {"web_fetch", "url"}} {
		if v, ok := action[of[1]].(string); ok && action["type"] == typ {
			return []callSlot{{ToolCall: guardrail.ToolCall{Name: of[0], Arguments: map[string]any{of[1]: v}}}}
		}
	}
	return nil
}

// answerCalls are the calls of tools in an answer.
func answerCalls(callType hook.CallType, resp map[string]any) []callSlot {
	var out []callSlot
	switch callType {
	case hook.CallTypeCompletion:
		var messages []any
		for _, c := range asList(resp["choices"]) {
			choice, _ := asMap(c)
			messages = append(messages, choice["message"])
		}
		return chatRequestCalls(messages, guardrail.Scope{})
	case hook.CallTypeAnthropicMessages:
		for _, b := range asList(resp["content"]) {
			block, _ := asMap(b)
			out = append(out, messagesCalls(block)...)
		}
		// LiteLLM checks these in a stream alone; a query is a text of the answer (see webSearchSlots)
		return append(out, slices.DeleteFunc(serverCalls(resp), func(call callSlot) bool {
			input, _ := asMap(call.Arguments)
			return input["query"] != nil
		})...)
	case hook.CallTypeResponses:
		for _, it := range asList(resp["output"]) {
			item, _ := asMap(it)
			out = append(out, responsesCallSlots(item)...)
		}
	}
	return out
}

// callsOutside are the calls of the Responses answer streamed that final has not.
func callsOutside(streamed, final map[string]any) map[string]any {
	held := callsOf(answerCalls(hook.CallTypeResponses, final))
	var items []any
	for _, it := range asList(streamed["output"]) {
		item, _ := asMap(it)
		for _, call := range responsesCallSlots(item) {
			if !slices.ContainsFunc(held, func(h guardrail.ToolCall) bool { return reflect.DeepEqual(h, call.ToolCall) }) {
				items = append(items, item)
			}
		}
	}
	return map[string]any{"output": items}
}

// maxToolDepth is how deeply the definition of a tool may be nested to be checked, counted from the field of
// the request it is in.
const maxToolDepth = 100

// toolDescriptions are the descriptions in each of the tools that a request offers: those of tools and
// functions, and of the items of a Responses input that bring tools.
func toolDescriptions(body map[string]any) (tools []guardrail.ToolTexts, slots [][]Slot) {
	add := func(list any, depth int) {
		for _, tool := range asList(list) {
			found, ok := descriptionSlots(tool, depth)
			if ok && len(found) == 0 {
				continue
			}
			tools, slots = append(tools, guardrail.ToolTexts{Texts: Texts(found), TooDeep: !ok}), append(slots, found)
		}
	}
	add(body["tools"], 1)
	add(body["functions"], 1)
	for _, it := range asList(body["input"]) {
		if item, _ := asMap(it); item["type"] == "additional_tools" || item["type"] == "tool_search_output" {
			add(item["tools"], 3)
		}
	}
	return tools, slots
}

// descriptionSlots are the descriptions at any depth of v. It is false when v is nested too deeply.
func descriptionSlots(v any, depth int) ([]Slot, bool) {
	if depth > maxToolDepth {
		return nil, false
	}
	var out []Slot
	add := func(child any) bool {
		found, ok := descriptionSlots(child, depth+1)
		out = append(out, found...)
		return ok
	}
	switch n := v.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(n)) {
			if slot, ok := fieldSlot(n, key); ok && key == "description" && strings.TrimSpace(slot.Text) != "" {
				out = append(out, slot)
			}
			if !add(n[key]) {
				return nil, false
			}
		}
	case []any:
		for _, child := range n {
			if !add(child) {
				return nil, false
			}
		}
	}
	return out, true
}
