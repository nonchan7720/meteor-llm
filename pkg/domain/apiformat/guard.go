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
	var c contents
	c.addBody(req.CallType, req.Body)
	for _, name := range fallbackLists {
		entries, _ := req.Body[name].([]any)
		c.addFallbacks(req.CallType, entries)
	}
	return guard(ctx, g, req, guardrail.InputRequest, event, c.slots, c.images, c.attachments)
}

// fallbackLists are the fields of a request that list its own fallbacks.
var fallbackLists = []string{"fallbacks", "context_window_fallbacks", "content_policy_fallbacks"}

// contents is what a guardrail reads of a request: all the content a provider may get for it, not the
// body's alone as in LiteLLM. An extra_body, and a fallback of the request's own, replace the body's.
type contents struct {
	slots               []Slot
	images, attachments []string
}

func (c *contents) add(ct hook.CallType, body map[string]any) {
	slots, images := RequestSlots(ct, body)
	c.slots, c.images = append(c.slots, slots...), append(c.images, images...)
	c.attachments = append(c.attachments, RequestAttachments(ct, body)...)
}

// addBody adds the content of body and of its extra_body, which is laid over the request the provider
// gets: one of OpenAI's APIs, whichever the client calls.
func (c *contents) addBody(ct hook.CallType, body map[string]any) {
	c.add(ct, body)
	if extra, ok := asMap(body["extra_body"]); ok {
		c.add(hook.CallTypeResponses, extra)
		c.add(hook.CallTypeCompletion, extra)
	}
}

// addFallbacks adds the content of a list of fallbacks: targets with parameters of their own, or the
// targets of each group.
func (c *contents) addFallbacks(ct hook.CallType, entries []any) {
	for _, e := range entries {
		target, ok := asMap(e)
		if !ok {
			continue
		}
		if _, isTarget := target["model"]; isTarget || len(target) != 1 {
			c.addBody(ct, target)
			continue
		}
		for _, v := range target {
			for _, t := range asList(v) {
				if target, ok := asMap(t); ok {
					c.addBody(ct, target)
				}
			}
		}
		// a target without a model, for the group that failed
		c.addBody(ct, target)
	}
}

// GuardResponse runs g over the texts of resp and writes the texts it returns back.
func GuardResponse(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any, event guardrail.EventHook) error {
	return guard(ctx, g, req, guardrail.InputResponse, event, ResponseSlots(req.CallType, resp), nil, nil)
}

func guard(ctx context.Context, g guardrail.Guardrail, req *hook.Request, inputType guardrail.InputType, event guardrail.EventHook,
	slots []Slot, images, attachments []string) error {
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
