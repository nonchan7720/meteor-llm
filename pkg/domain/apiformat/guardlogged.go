package apiformat

import (
	"context"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// GuardLogged runs the logging_only guardrail g over what the log of the call req holds: the texts of its
// messages (not its system prompt or attachments), then those of its answer resp, which g may
// rewrite. The runs are recorded on req; a refusal has no other effect than to skip the answer, as
// LiteLLM's does.
func GuardLogged(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any) {
	base := g.Base()
	if base.LoggingOnlyScope != "output" {
		body := map[string]any{"messages": req.Body["messages"], "input": req.Body["input"]}
		slots, _ := RequestSlots(req.CallType, body)
		if len(slots) > 0 {
			_, err := guardrail.Apply(ctx, g, guardrail.Inputs{Texts: Texts(slots), Model: req.Model}, req, guardrail.InputRequest, guardrail.LoggingOnly)
			if err != nil && !base.LoggingOnlyContinue {
				return
			}
		}
	}
	if base.LoggingOnlyScope == "input" || resp == nil {
		return
	}
	if req.CallType == hook.CallTypeAnthropicMessages {
		// LiteLLM logs a Messages answer as a chat completion
		req.CallType, resp = hook.CallTypeCompletion, asLoggedChat(resp)
	}
	_ = GuardResponse(ctx, g, req, resp, guardrail.LoggingOnly)
}

// asLoggedChat is what a guardrail checks of a Messages answer in the shape of a chat completion: its text
// blocks as one text, and whether it calls tools.
func asLoggedChat(resp map[string]any) map[string]any {
	var text strings.Builder
	for _, b := range asList(resp["content"]) {
		if block, _ := asMap(b); block["type"] == "text" {
			s, _ := block["text"].(string)
			text.WriteString(s)
		}
	}
	message := map[string]any{"role": "assistant", "content": text.String()}
	if callsTools(hook.CallTypeAnthropicMessages, resp) {
		message["tool_calls"] = []any{map[string]any{}}
	}
	return map[string]any{"choices": []any{map[string]any{"message": message}}}
}
