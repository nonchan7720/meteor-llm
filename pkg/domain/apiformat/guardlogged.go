package apiformat

import (
	"context"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// GuardLogged runs the logging_only guardrail g over what the log of the call req holds: the texts of its
// messages and stored prompt (not its system prompt or attachments), then those of its answer resp. The runs are recorded on
// req, and what g masks is written back to req.Body and resp, which are the log's own; it returns which of
// them changed. LiteLLM logs the original. A refusal has no other effect than to skip the answer, as
// LiteLLM's does.
func GuardLogged(ctx context.Context, g guardrail.Guardrail, req *hook.Request, resp map[string]any) (request, answer bool) {
	base := g.Base()
	if base.LoggingOnlyScope != "output" {
		body := map[string]any{"messages": req.Body["messages"], "input": req.Body["input"], "prompt": req.Body["prompt"]}
		slots, _ := RequestSlots(req.CallType, body)
		had := len(slots) > 0
		slots = inScope(req.CallType, slots, base.Scope, guardrail.LoggingOnly)
		if had && len(slots) == 0 && req.CallType == hook.CallTypeCompletion {
			guardrail.NotRun(g, req, nothingInScope, guardrail.LoggingOnly)
		}
		if len(slots) > 0 {
			inputs := guardrail.Inputs{Texts: Texts(slots), Model: req.Model}
			if base.Scope.LatestUser {
				inputs.Latest = latestUser(req.CallType, body, slots, guardrail.LoggingOnly)
			}
			out, err := guardrail.Apply(ctx, g, inputs, req, guardrail.InputRequest, guardrail.LoggingOnly)
			if err != nil && !base.LoggingOnlyContinue {
				return false, false
			}
			if err == nil && len(out.Texts) == len(slots) {
				for i, s := range slots {
					if out.Texts[i] != s.Text {
						s.Set(out.Texts[i])
						request = true
					}
				}
				for _, k := range []string{"input", "prompt"} {
					if req.Body[k] != nil {
						req.Body[k] = body[k]
					}
				}
			}
		}
	}
	if base.LoggingOnlyScope == "input" || resp == nil {
		return request, false
	}
	checked := resp
	if req.CallType == hook.CallTypeAnthropicMessages {
		// LiteLLM logs a Messages answer as a chat completion
		req.CallType, checked = hook.CallTypeCompletion, asLoggedChat(resp)
	}
	req.AnswerMasked = false
	_ = GuardResponse(ctx, g, req, checked, guardrail.LoggingOnly)
	if text, ok := loggedText(checked); ok && req.AnswerMasked && resp["content"] != nil {
		resp["content"] = maskedMessage(resp, text)["content"]
	}
	return request, req.AnswerMasked
}

// loggedText is the text of an answer as asLoggedChat made it.
func loggedText(resp map[string]any) (string, bool) {
	choices := asList(resp["choices"])
	if len(choices) == 0 {
		return "", false
	}
	choice, _ := asMap(choices[0])
	msg, _ := asMap(choice["message"])
	text, ok := msg["content"].(string)
	return text, ok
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
