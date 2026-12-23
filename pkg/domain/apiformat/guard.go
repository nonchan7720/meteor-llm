package apiformat

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// GuardRequest runs g over the texts, images and attachments of req.Body and writes the texts it returns back
// (LiteLLM's UnifiedLLMGuardrails on the request). g is applied to a request with nothing to check too,
// though it is not asked. What its scope leaves out is neither checked nor written to.
func GuardRequest(ctx context.Context, g guardrail.Guardrail, req *hook.Request, event guardrail.EventHook) error {
	scope := g.Base().Scope
	slots, images := RequestSlots(req.CallType, req.Body)
	had := len(slots) > 0
	slots = inScope(req.CallType, slots, scope, event)
	files := attachmentsInScope(req.CallType, req.Body, scope)
	if len(files) == 0 {
		images = nil
	}
	var latest []int
	if scope.LatestUser {
		latest = latestUser(req.CallType, req.Body, slots, event)
	}
	if event == guardrail.DuringCall {
		if scope.LatestUser {
			slots, latest = pick(slots, latest), nil
		}
		// LiteLLM's moderation hook reads a Messages request's messages, then what they leave out
		slices.SortStableFunc(slots, func(a, b Slot) int { return cmp.Compare(a.part, b.part) })
	}
	toolSlots := checkedTools(g, req.CallType, req.Body, event)
	inputs := guardrail.Inputs{Texts: Texts(slots), Images: images, Attachments: files, Latest: latest, Model: req.Model}
	if err := guard(ctx, g, req, guardrail.InputRequest, event, slots, toolSlots, inputs, false); err != nil {
		return err
	}
	if had && len(slots) == 0 && len(files) == 0 && len(toolSlots.calls) == 0 && event == guardrail.PreCall && req.CallType == hook.CallTypeCompletion {
		guardrail.NotRun(g, req, nothingInScope, event)
	}
	return nil
}

// nothingInScope is what LiteLLM logs of a guardrail whose scope leaves nothing of a Chat Completions request.
const nothingInScope = "no scannable content after message scoping"

// pick are the slots at positions.
func pick(slots []Slot, positions []int) []Slot {
	picked := make([]Slot, len(positions))
	for i, p := range positions {
		picked[i] = slots[p]
	}
	return picked
}

// GuardResponse runs g over the texts of resp and writes the texts it returns back. What the model
// thought, of a Responses answer, is scanned on its own after what it answered, as LiteLLM's
// OpenAIResponsesHandler scans it. What no guardrail reads of an answer that was masked is masked too (see
// unreadMask).
func GuardResponse(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any, event guardrail.EventHook) error {
	if err := guardAnswer(ctx, g, req, event, ResponseSlots(req.CallType, resp), resp, callsTools(req.CallType, resp)); err != nil {
		return err
	}
	if req.CallType == hook.CallTypeResponses {
		if err := guardAnswer(ctx, g, req, event, distinct(reasoningSlots(resp, nil)), nil, false); err != nil {
			return err
		}
	}
	unreadOf(req).in(resp)
	return nil
}

// ClassUnappliableRewrite is LiteLLM's exception for masked texts that cannot be put back in a request.
const ClassUnappliableRewrite = "UnappliableRequestRewrite"

// guardAnswer runs g over the texts of an answer, and over the calls of tools in resp when it checks them.
func guardAnswer(ctx context.Context, g guardrail.Guardrail, req *hook.Request, event guardrail.EventHook, slots []Slot, resp map[string]any, calls bool) error {
	var tools toolSlots
	if g.Base().Tools.Calls {
		tools.calls = answerCalls(req.CallType, resp)
		for i := range tools.calls {
			tools.calls[i].Set = nil // a mask of an answer's call is a block
		}
	}
	return guard(ctx, g, req, guardrail.InputResponse, event, slots, tools, guardrail.Inputs{Texts: Texts(slots), Model: req.Model}, calls)
}

// guard runs g over inputs, the texts of which are those of slots, and over tools. calls is whether the
// answer calls tools: g is then asked, and its run logged, though it may have no text to check.
func guard(ctx context.Context, g guardrail.Guardrail, req *hook.Request, inputType guardrail.InputType, event guardrail.EventHook,
	slots []Slot, tools toolSlots, inputs guardrail.Inputs, calls bool) error {
	inputs.ToolCalls, inputs.Tools = callsOf(tools.calls), tools.tools
	if len(slots) == 0 && !tools.any() && len(inputs.Images) == 0 && len(inputs.Attachments) == 0 && !calls {
		req.AddAppliedGuardrail(g.Base().Name)
		return nil
	}
	out, err := guardrail.Apply(ctx, g, inputs, req, inputType, event)
	if err != nil {
		return err
	}
	if len(out.Texts) != len(slots) || !tools.write(out) {
		if event == guardrail.DuringCall {
			// the call was sent as it is, whatever is masked
			req.SentUnmasked = true
			return nil
		}
		// the texts cannot be put back where they came from; letting the original through could leak
		// what the guardrail meant to mask
		return &hook.ServiceError{
			Service:    g.Base().Name,
			StatusCode: http.StatusInternalServerError,
			Message: fmt.Sprintf("Guardrail '%s' rewrote the %s in a way this endpoint cannot apply, so the %[2]s was rejected rather than sent unrewritten",
				g.Base().Name, inputType),
			Class: ClassUnappliableRewrite, Type: "internal_server_error",
		}
	}
	for i, s := range slots {
		if out.Texts[i] != s.Text {
			req.AnswerMasked = req.AnswerMasked || inputType == guardrail.InputResponse
			req.SentUnmasked = req.SentUnmasked || event == guardrail.DuringCall
			s.Set(out.Texts[i])
		}
	}
	return nil
}

// responsesCalls are the items of a Responses answer that LiteLLM takes for calls of a tool.
var responsesCalls = map[any]bool{
	"function_call": true, "custom_tool_call": true, "tool_search_call": true, "web_search_call": true,
}

// callsTools is whether the answer resp calls tools.
func callsTools(callType hook.CallType, resp map[string]any) bool {
	items, calls := asList(resp["output"]), responsesCalls
	switch callType {
	case hook.CallTypeCompletion:
		for _, c := range asList(resp["choices"]) {
			choice, _ := asMap(c)
			if msg, _ := asMap(choice["message"]); len(asList(msg["tool_calls"])) > 0 {
				return true
			}
		}
		return false
	case hook.CallTypeAnthropicMessages:
		items, calls = asList(resp["content"]), map[any]bool{"tool_use": true, "mcp_tool_use": true}
	}
	return slices.ContainsFunc(items, func(it any) bool {
		item, _ := asMap(it)
		return calls[item["type"]]
	})
}
