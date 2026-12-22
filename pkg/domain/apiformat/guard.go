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
// though it is not asked.
func GuardRequest(ctx context.Context, g guardrail.Guardrail, req *hook.Request, event guardrail.EventHook) error {
	slots, images := RequestSlots(req.CallType, req.Body)
	if event == guardrail.DuringCall {
		// LiteLLM's moderation hook reads a Messages request's messages, then what they leave out
		slices.SortStableFunc(slots, func(a, b Slot) int { return cmp.Compare(a.part, b.part) })
	}
	return guard(ctx, g, req, guardrail.InputRequest, event, slots, images, RequestAttachments(req.CallType, req.Body), false)
}

// GuardResponse runs g over the texts of resp and writes the texts it returns back. What the model
// thought, of a Responses answer, is scanned on its own after what it answered, as LiteLLM's
// OpenAIResponsesHandler scans it. What no guardrail reads of an answer that was masked is masked too (see
// unreadMask).
func GuardResponse(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any, event guardrail.EventHook) error {
	if err := guard(ctx, g, req, guardrail.InputResponse, event, ResponseSlots(req.CallType, resp), nil, nil, callsTools(req.CallType, resp)); err != nil {
		return err
	}
	if req.CallType == hook.CallTypeResponses {
		if err := guard(ctx, g, req, guardrail.InputResponse, event, distinct(reasoningSlots(resp, nil)), nil, nil, false); err != nil {
			return err
		}
	}
	unreadOf(req, maskToolArguments).in(resp)
	return nil
}

// ClassUnappliableRewrite is LiteLLM's exception for masked texts that cannot be put back in a request.
const ClassUnappliableRewrite = "UnappliableRequestRewrite"

// guard runs g over what there is to check. calls is whether the answer calls tools: g is then asked, and
// its run logged, though it may have no text to check.
func guard(ctx context.Context, g guardrail.Guardrail, req *hook.Request, inputType guardrail.InputType, event guardrail.EventHook,
	slots []Slot, images []string, attachments []guardrail.Attachment, calls bool) error {
	if len(slots) == 0 && len(images) == 0 && len(attachments) == 0 && !calls {
		req.AddAppliedGuardrail(g.Base().Name)
		return nil
	}
	inputs := guardrail.Inputs{Texts: Texts(slots), Images: images, Attachments: attachments, Model: req.Model}
	out, err := guardrail.Apply(ctx, g, inputs, req, inputType, event)
	if err != nil {
		return err
	}
	if len(out.Texts) != len(slots) {
		if event == guardrail.DuringCall {
			// the call was sent as it is, whatever is masked
			req.SentUnmasked = true
			return nil
		}
		// the texts cannot be put back where they came from; letting the original through could leak
		// what the guardrail meant to mask
		unappliable := &hook.ServiceError{
			Service:    g.Base().Name,
			StatusCode: http.StatusInternalServerError,
			Message: fmt.Sprintf("Guardrail '%s' rewrote the %s in a way this endpoint cannot apply, so the %[2]s was rejected rather than sent unrewritten",
				g.Base().Name, inputType),
			Class: ClassUnappliableRewrite, Type: "internal_server_error",
		}
		guardrail.Refuse(req, g, event, inputType, inputs, unappliable)
		return unappliable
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
