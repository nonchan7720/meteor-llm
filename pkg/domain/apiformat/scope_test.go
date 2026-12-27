package apiformat_test

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

const (
	scopedChat = `{"messages":[{"role":"System","content":"sys"},{"role":"developer","content":"dev"},{"role":"user","content":"one"},
		{"role":"assistant","content":"as"},{"role":"tool","tool_call_id":"c","content":"res"},{"role":"user","content":[{"type":"text","text":"two"},{"type":"text","text":"two b"}]},
		{"role":"function","name":"f","content":"fn"}]}`
	scopedMessages = `{"system":"sys","messages":[{"role":"user","content":"one"},{"role":"system","content":"mid"},{"role":"assistant","content":"as"},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"res"},{"type":"text","text":"two"}]},
		{"role":"assistant","content":[{"type":"web_search_tool_result","text":"beside","content":[{"type":"web_search_result","title":"found"}]}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"u","content":[{"type":"text","text":"res b"}]}]}]}`
	scopedResponses = `{"instructions":"sys","input":[{"role":"system","content":"isys"},{"role":"user","content":"one"},{"type":"function_call_output","call_id":"c","output":"res"},
		{"role":"user","content":[{"type":"input_text","text":"two"}]},{"type":"mcp_call_output","output":"mcp"},{"role":"assistant","content":"as"}]}`
)

// What each setting leaves of a request, as LiteLLM reads it: during_call reads the messages of the OpenAI APIs
// whatever is left out, but for the latest message of the user.
func TestScope(t *testing.T) {
	t.Parallel()
	skipSystem, skipTool := guardrail.Scope{SkipSystem: true}, guardrail.Scope{SkipTool: true}
	onlyTool, latest := guardrail.Scope{OnlyToolResults: true}, guardrail.Scope{LatestUser: true}
	for _, c := range []struct {
		callType    hook.CallType
		body        string
		scope       guardrail.Scope
		pre, during string
	}{
		{hook.CallTypeCompletion, scopedChat, skipSystem, "dev|one|as|res|two|two b|fn", ""},
		{hook.CallTypeCompletion, scopedChat, skipTool, "sys|dev|one|as|two|two b|fn", ""},
		{hook.CallTypeCompletion, scopedChat, onlyTool, "res|fn", ""},
		{hook.CallTypeCompletion, scopedChat, latest, "two|two b", "two|two b"},
		{hook.CallTypeAnthropicMessages, scopedMessages, skipSystem, "one|mid|as|res|two|beside|found|res b", "one|mid|as|two|res|beside|found|res b"},
		{hook.CallTypeAnthropicMessages, scopedMessages, skipTool, "sys|one|mid|as|two|beside", "one|mid|as|two|sys|beside"},
		{hook.CallTypeAnthropicMessages, scopedMessages, onlyTool, "res|found|res b", "one|mid|as|two|res|beside|found|res b"},
		{hook.CallTypeAnthropicMessages, scopedMessages, latest, "two", "-"},
		{hook.CallTypeResponses, scopedResponses, skipSystem, "one|res|two|mcp|as", ""},
		{hook.CallTypeResponses, scopedResponses, skipTool, "sys|isys|one|two|as", ""},
		{hook.CallTypeResponses, scopedResponses, onlyTool, "res|mcp", ""},
		{hook.CallTypeResponses, scopedResponses, latest, "two", "two"},
		// the text of a request that is one text is the user's
		{hook.CallTypeResponses, `{"instructions":"sys","input":"one"}`, latest, "one", "one"},
		// an item that names no role is the user's too
		{hook.CallTypeResponses, `{"input":[{"role":"user","content":"one"},{"type":"mcp_call_output","output":"o","content":"two"},{"role":"assistant","content":"as"}]}`, latest, "two", "two"},
		{hook.CallTypeResponses, `{"input":[{"role":"user","content":"one"},{"type":"shell_call_output","role":"user","output":"o"}]}`, latest, "one", "one"},
		// LiteLLM reads nothing of a message of search results alone, so the one before it is checked as well
		{hook.CallTypeAnthropicMessages, `{"messages":[{"role":"user","content":"one"},{"role":"user","content":[{"type":"search_result","title":"found"}]}]}`, latest, "one|found", "found"},
	} {
		for event, want := range map[guardrail.EventHook]string{guardrail.PreCall: c.pre, guardrail.DuringCall: c.during} {
			g := &fakeGuard{base: guardrail.Base{Name: "g", Scope: c.scope}, apply: upperAll}
			req := &hook.Request{CallType: c.callType, Body: jsonMap(t, c.body)}
			all := apiformat.Texts(mustSlots(apiformat.RequestSlots(req.CallType, req.Body)))
			if err := apiformat.GuardRequest(t.Context(), g, req, event); err != nil {
				t.Fatal(err)
			}
			got := []string{}
			if len(g.seen) > 0 {
				got = g.seen[0].Texts
				if at := g.seen[0].Latest; at != nil {
					got = nil
					for _, i := range at {
						got = append(got, g.seen[0].Texts[i])
					}
				}
			}
			if joined := cmp.Or(strings.Join(got, "|"), "-"); joined != cmp.Or(want, strings.Join(all, "|")) {
				t.Errorf("%s %s %+v: checked %s, want %s", c.callType, event, c.scope, joined, want)
			}
			if c.scope.LatestUser {
				continue
			}
			// what is left out is not written to
			for i, text := range apiformat.Texts(mustSlots(apiformat.RequestSlots(req.CallType, req.Body))) {
				if checked := slices.Contains(got, all[i]); (text == strings.ToUpper(all[i])) != checked {
					t.Errorf("%s %s %+v: %q became %q", c.callType, event, c.scope, all[i], text)
				}
			}
		}
	}
}

// A setting leaves out the attachments of what it leaves out, on every event.
func TestScopeOfAttachments(t *testing.T) {
	t.Parallel()
	doc := func(title string) string {
		return `{"type":"document","title":"` + title + `","source":{"type":"text","media_type":"text/plain","data":"d"}}`
	}
	messages := `{"messages":[{"role":"user","content":[` + doc("one") + `]},{"role":"user","content":[` + doc("two") + `,{"type":"text","text":"x"}]},
		{"role":"assistant","content":"as"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[` + doc("tool") + `]}]}]}`
	responses := `{"input":[{"role":"user","content":[{"type":"input_file","file_id":"one"}]},{"content":[{"type":"input_file","file_id":"two"}]},
		{"type":"function_call_output","call_id":"c","output":[{"type":"input_file","file_id":"tool"}]}]}`
	for _, c := range []struct {
		callType hook.CallType
		body     string
		scope    guardrail.Scope
		want     int
	}{
		{hook.CallTypeAnthropicMessages, messages, guardrail.Scope{}, 3},
		{hook.CallTypeAnthropicMessages, messages, guardrail.Scope{SkipTool: true}, 2},
		{hook.CallTypeAnthropicMessages, messages, guardrail.Scope{OnlyToolResults: true}, 1},
		{hook.CallTypeAnthropicMessages, messages, guardrail.Scope{LatestUser: true}, 2},
		{hook.CallTypeResponses, responses, guardrail.Scope{SkipSystem: true}, 3},
		{hook.CallTypeResponses, responses, guardrail.Scope{SkipTool: true}, 2},
		{hook.CallTypeResponses, responses, guardrail.Scope{OnlyToolResults: true}, 1},
		// LiteLLM's last message of the user names the role; the texts are of the one after it
		{hook.CallTypeResponses, responses, guardrail.Scope{LatestUser: true}, 2},
	} {
		for _, event := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall} {
			g := &fakeGuard{base: guardrail.Base{Name: "g", Scope: c.scope}, apply: upperAll}
			if err := apiformat.GuardRequest(t.Context(), g, &hook.Request{CallType: c.callType, Body: jsonMap(t, c.body)}, event); err != nil {
				t.Fatal(err)
			}
			if got := g.seen[0].Attachments; len(got) != c.want {
				t.Errorf("%s %s %+v: %v, want %d", c.callType, event, c.scope, got, c.want)
			}
		}
	}
}

// A Chat Completions request of which the scope leaves nothing is logged as one that was not checked.
func TestNothingInScope(t *testing.T) {
	t.Parallel()
	body := `{"messages":[{"role":"user","content":"one"}]}`
	g := &fakeGuard{base: guardrail.Base{Name: "g", Scope: guardrail.Scope{OnlyToolResults: true}}, apply: upperAll}
	req := &hook.Request{CallType: hook.CallTypeCompletion, Body: jsonMap(t, body)}
	if err := apiformat.GuardRequest(t.Context(), g, req, guardrail.PreCall); err != nil {
		t.Fatal(err)
	}
	if info := req.GuardrailInformation; len(g.seen) != 0 || len(info) != 1 || info[0].GuardrailStatus != hook.GuardrailNotRun ||
		info[0].GuardrailResponse != "no scannable content after message scoping" || !slices.Equal(req.AppliedGuardrails, []string{"g"}) {
		t.Errorf("logged %+v, applied %v", info, req.AppliedGuardrails)
	}
	if got := canonical(t, req.GuardrailInformation[0]); !strings.Contains(got, `"start_time":null,"end_time":null,"duration":null`) {
		t.Errorf("logged %s", got)
	}
}
