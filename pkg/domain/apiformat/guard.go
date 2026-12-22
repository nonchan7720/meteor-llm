package apiformat

import (
	"context"
	"fmt"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// GuardRequest runs g over the texts, images and attachments of req.Body and writes the texts it returns back
// (LiteLLM's UnifiedLLMGuardrails on the request). A request with nothing to check is not sent to g.
func GuardRequest(ctx context.Context, g guardrail.Guardrail, req *hook.Request, event guardrail.EventHook) error {
	slots, images := RequestSlots(req.CallType, req.Body)
	return guard(ctx, g, req, guardrail.InputRequest, event, slots, images, RequestAttachments(req.CallType, req.Body))
}

// GuardResponse runs g over the texts of resp and writes the texts it returns back. What the model
// thought, of a Responses answer, is scanned on its own after what it answered, as LiteLLM's
// OpenAIResponsesHandler scans it.
func GuardResponse(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any, event guardrail.EventHook) error {
	if err := guard(ctx, g, req, guardrail.InputResponse, event, ResponseSlots(req.CallType, resp), nil, nil); err != nil {
		return err
	}
	if req.CallType != hook.CallTypeResponses {
		return nil
	}
	return guard(ctx, g, req, guardrail.InputResponse, event, distinct(reasoningSlots(resp, nil)), nil, nil)
}

func guard(ctx context.Context, g guardrail.Guardrail, req *hook.Request, inputType guardrail.InputType, event guardrail.EventHook,
	slots []Slot, images []string, attachments []guardrail.Attachment) error {
	if len(slots) == 0 && len(images) == 0 && len(attachments) == 0 {
		return nil
	}
	inputs := guardrail.Inputs{Texts: Texts(slots), Images: images, Attachments: attachments, Model: req.Model}
	out, err := guardrail.Apply(ctx, g, inputs, req, inputType, event)
	if err != nil {
		return err
	}
	if len(out.Texts) != len(slots) {
		// the texts cannot be put back where they came from; letting the original through could leak
		// what the guardrail meant to mask
		return &hook.ServiceError{
			Service:    g.Base().Name,
			StatusCode: 500,
			Message:    fmt.Sprintf("guardrail returned %d texts for %d", len(out.Texts), len(slots)),
		}
	}
	for i, s := range slots {
		if out.Texts[i] != s.Text {
			s.Set(out.Texts[i])
		}
	}
	return nil
}
