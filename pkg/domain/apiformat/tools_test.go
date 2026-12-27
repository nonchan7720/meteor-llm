package apiformat_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

const (
	calledChat = `{"messages":[{"role":"user","content":"hi"},{"role":"system","content":"s","tool_calls":[{"function":{"name":"sys"}}]},
		{"role":"assistant","content":null,"function_call":{"name":"old","arguments":"1"},"provider_specific_fields":{"server_tool_calls":[{"function":{"name":"srv","arguments":"2"}}]},
		"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"3"}},{"id":"b","type":"custom","custom":{"name":"cu","input":"4"}}]}]}`
	calledMessages = `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{"k":"v"}},
		{"type":"mcp_tool_use","id":"b","name":"m","input":{}},{"type":"tool_use","name":"no id","input":{}},{"type":"server_tool_use","id":"c","name":"web_search","input":{"query":"q"}}]}]}`
	calledResponses = `{"input":[{"role":"user","content":"hi"},{"type":"function_call","name":"f","arguments":"1"},{"type":"custom_tool_call","input":"2"},{"type":"shell_call","action":{"commands":["ls"]}}]}`
)

// toolGuard checks the texts of tools, and masks the arguments of every call and every description.
func toolGuard(scope guardrail.Scope) *fakeGuard {
	return &fakeGuard{base: guardrail.Base{Name: "g", Scope: scope, Tools: guardrail.ToolScans{Calls: true, Descriptions: true}},
		apply: func(in guardrail.Inputs) (guardrail.Inputs, error) {
			out := in
			out.ToolCalls, out.Tools = nil, nil
			for _, c := range in.ToolCalls {
				out.ToolCalls = append(out.ToolCalls, guardrail.ToolCall{Name: c.Name, Arguments: "masked", Masked: c.Arguments != nil})
			}
			for _, tool := range in.Tools {
				texts := make([]string, len(tool.Texts))
				for i, text := range tool.Texts {
					texts[i] = strings.ToUpper(text)
				}
				out.Tools = append(out.Tools, guardrail.ToolTexts{Texts: texts, TooDeep: tool.TooDeep})
			}
			return out, nil
		}}
}

func called(g *fakeGuard) string {
	var out []string
	for _, in := range g.seen {
		for _, c := range in.ToolCalls {
			out = append(out, fmt.Sprintf("%s %v", c.Name, c.Arguments))
		}
	}
	return strings.Join(out, "|")
}

// The calls of a request's history are checked, and what is masked of them is written back.
func TestGuardRequestToolCalls(t *testing.T) {
	t.Parallel()
	skipSystem := guardrail.Scope{SkipSystem: true}
	for _, c := range []struct {
		callType   hook.CallType
		body       string
		scope      guardrail.Scope
		want, sent string
	}{
		{hook.CallTypeCompletion, calledChat, guardrail.Scope{}, "sys <nil>|f 3|cu 4|srv 2|old 1", `"input":"masked"`},
		{hook.CallTypeCompletion, calledChat, skipSystem, "f 3|cu 4|srv 2|old 1", `"function_call":{"arguments":"masked","name":"old"}`},
		{hook.CallTypeAnthropicMessages, calledMessages, guardrail.Scope{OnlyToolResults: true}, "f map[k:v]|m map[]", `"input":"masked"`},
		{hook.CallTypeResponses, calledResponses, guardrail.Scope{SkipTool: true}, "f 1|custom_tool 2", `"arguments":"masked"`},
	} {
		g := toolGuard(c.scope)
		req := &hook.Request{CallType: c.callType, Body: jsonMap(t, c.body)}
		if err := apiformat.GuardRequest(t.Context(), g, req, guardrail.PreCall); err != nil {
			t.Fatal(err)
		}
		if got := called(g); got != c.want {
			t.Errorf("%s %+v: checked %s, want %s", c.callType, c.scope, got, c.want)
		}
		if got := canonical(t, req.Body); !strings.Contains(got, c.sent) {
			t.Errorf("%s: sent %s", c.callType, got)
		}
		g = toolGuard(c.scope)
		g.base.Tools = guardrail.ToolScans{}
		if err := apiformat.GuardRequest(t.Context(), g, req, guardrail.PreCall); err != nil || called(g) != "" {
			t.Errorf("%s: checked %s without the setting, %v", c.callType, called(g), err)
		}
	}
	// a place that takes a text alone
	req := &hook.Request{CallType: hook.CallTypeResponses, Body: jsonMap(t, `{"input":[{"type":"function_call","name":"f","arguments":{"a":"b"}}]}`)}
	g := toolGuard(guardrail.Scope{})
	g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) {
		in.ToolCalls = []guardrail.ToolCall{{Name: "f", Arguments: map[string]any{"a": "x"}, Masked: true}}
		return in, nil
	}
	if err := apiformat.GuardRequest(t.Context(), g, req, guardrail.PreCall); err == nil {
		t.Error("a mask that could not be written back was let through")
	}
}

// The calls of an answer are checked, whole and streamed.
func TestGuardAnswerToolCalls(t *testing.T) {
	t.Parallel()
	const (
		chat      = `{"choices":[{"message":{"content":null,"function_call":{"name":"old","arguments":"1"},"tool_calls":[{"function":{"name":"f","arguments":"2"}}]}}]}`
		messages  = `{"content":[{"type":"server_tool_use","name":"web_search","input":{"query":"q"}},{"type":"server_tool_use","name":"code_execution","input":{"code":"c"}},{"type":"tool_use","id":"a","name":"f","input":{"k":"v"}}]}`
		responses = `{"output":[{"type":"function_call","name":"f","arguments":"1"},{"type":"tool_search_call","arguments":{"q":"t"}},{"type":"web_search_call","id":"ws_1","action":{"type":"search","query":"openai"}},
			{"type":"web_search_call","id":"ws_srvtoolu_1","action":{"type":"search","query":"claude"}},{"type":"web_search_call","id":"ws_srvtoolu_2","action":{"type":"open_page","url":"u"}}]}`
	)
	for _, c := range []struct {
		callType        hook.CallType
		answer          string
		want, wantInLog string
	}{
		{hook.CallTypeCompletion, chat, "f 2|old 1", ""},
		{hook.CallTypeAnthropicMessages, messages, "f map[k:v]|code_execution map[code:c]", "f map[k:v]|web_search map[query:q]|code_execution map[code:c]"},
		{hook.CallTypeResponses, responses, "f 1|tool_search map[q:t]|web_search map[query:claude]|web_fetch map[url:u]", ""},
	} {
		for _, logged := range []bool{false, true} {
			g := toolGuard(guardrail.Scope{})
			g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) { return in, nil }
			req, want := &hook.Request{CallType: c.callType}, c.want
			if logged {
				if c.wantInLog != "" {
					want = c.wantInLog
				}
				apiformat.GuardLogged(t.Context(), g, req, jsonMap(t, c.answer))
			} else if err := apiformat.GuardResponse(t.Context(), g, req, jsonMap(t, c.answer), guardrail.PostCall); err != nil {
				t.Fatal(err)
			}
			if got := called(g); got != want {
				t.Errorf("%s, logged %v: checked %s, want %s", c.callType, logged, got, want)
			}
		}
	}

	// a call that streamed is checked though the last event has it no more, or was of a stream that a fallback continued
	g := toolGuard(guardrail.Scope{})
	stream := streamOf(hook.CallTypeResponses,
		`{"type":"response.created","response":{"output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"c","name":"early","arguments":"0"}}`,
		`{"type":"response.created","response":{"output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"a","name":"lost","arguments":"1"}}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"b","name":"kept","arguments":"2"}}`,
		`{"type":"response.completed","response":{"output":[{"type":"function_call","id":"b","name":"kept","arguments":"2"}]}}`)
	if err := stream.Guard(t.Context(), g, &hook.Request{CallType: hook.CallTypeResponses}); err == nil {
		t.Error("a mask of an answer's call was let through")
	}
	g.apply = func(in guardrail.Inputs) (guardrail.Inputs, error) { return in, nil }
	g.seen = nil
	if err := stream.Guard(t.Context(), g, &hook.Request{CallType: hook.CallTypeResponses}); err != nil || called(g) != "kept 2|early 0|lost 1" {
		t.Errorf("streamed: checked %s, %v", called(g), err)
	}
}

// The descriptions of a request's tools are checked tool by tool, at any depth, and masked in place.
func TestGuardToolDescriptions(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`{"a":`, 101) + `1` + strings.Repeat(`}`, 101)
	body := jsonMap(t, `{"messages":[{"role":"user","content":"hi"}],"functions":[{"description":"fn"}],"tools":[
		{"function":{"description":"tool","parameters":{"properties":{"description":{"description":"inner"},"b":{"description":" "}}}}},{"name":"none"},`+deep+`],
		"input":[{"type":"additional_tools","tools":[{"description":"added"}]},{"type":"message","tools":[{"description":"not a tool"}]}]}`)
	g := toolGuard(guardrail.Scope{})
	if err := apiformat.GuardRequest(t.Context(), g, &hook.Request{CallType: hook.CallTypeCompletion, Body: body}, guardrail.PreCall); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(g.seen[0].Tools); got != "[{[tool inner] false} {[] true} {[fn] false} {[added] false}]" {
		t.Errorf("checked %s", got)
	}
	for _, want := range []string{`"description":"TOOL"`, `"description":"INNER"`, `"description":"FN"`, `"description":"ADDED"`} {
		if got := canonical(t, body); !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
}

// What a logging_only guardrail masks of a call or a tool is masked in the log.
func TestGuardLoggedTools(t *testing.T) {
	t.Parallel()
	body := jsonMap(t, `{"messages":[{"role":"assistant","content":null,"tool_calls":[{"function":{"name":"f","arguments":"1"}}]}],"tools":[{"description":"tool"}]}`)
	changed, _ := apiformat.GuardLogged(t.Context(), toolGuard(guardrail.Scope{}), &hook.Request{CallType: hook.CallTypeCompletion, Body: body}, nil)
	if got := canonical(t, body); !changed || !strings.Contains(got, `"arguments":"masked"`) || !strings.Contains(got, `"description":"TOOL"`) {
		t.Errorf("changed %v: %s", changed, got)
	}
}
