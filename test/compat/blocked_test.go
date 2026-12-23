//go:build compat

package compat_test

import (
	"slices"
	"strings"
	"testing"
)

// blockedCases are the cases a guardrail blocks and whose log is compared. LiteLLM logs the conversation of
// such a call; meteor-llm logs that it was blocked in its place (the owner's decision: a blocked text is in no
// log). Everything else of their logs is compared.
var blockedCases = func() []string {
	var out []string
	add := func(prefix string, names ...string) {
		for _, name := range names {
			out = append(out, prefix+name)
		}
	}
	for _, api := range []string{"responses", "chat", "messages"} {
		for _, guard := range []string{"post", "mask", "soft-post"} {
			add("TestGuardrails/"+api+"/"+guard+"/", "block", "stream-block")
		}
		add("TestGuardrails/"+api+"/", "pre/input-blockme", "during/input-blockme")
		add("TestGuardrailCalls/"+api+"/pre/", "empty-block")
		for _, at := range []string{"during", "during-stream", "post", "post-stream"} {
			add("TestGuardrailCalls/cached/"+at+"/"+api+"/", "hit")
		}
	}
	add("TestGuardrails/responses/post/", "reasoning-block", "stream-reasoning-block", "reasoning-content", "reasoning-encrypted", "provider-thinking")
	add("TestGuardrails/responses/mask/", "reasoning-block", "stream-reasoning-block")
	add("TestGuardrails/chat/", "post/refusal-block", "mask/refusal-block")
	add("TestGuardrails/messages/pre/", "document-title", "document-mask")
	add("TestGuardrailCalls/messages/post/", "web-search-query", "web-search-title", "mcp-result")
	add("TestGuardrailCalls/messages/pre/", "tool-result", "document-pdf")
	add("TestGuardrailCalls/responses/pre/", "tool-output")
	add("TestGuardrailCalls/chat/pre/", "tool-message", "image-url")
	add("TestGuardrailCalls/cached/", "during-stream/chat-priced/hit", "post-stream/chat-priced/hit")
	add("TestGuardrailLogs/", "apply/block", "chat/list-block", "responses/block", "chat/block", "messages/block", "chat/answer-block")
	return out
}()

// blockedMessages is the conversation meteor-llm logs of a blocked call.
const blockedMessages = `[{"content":"[blocked by guardrail]","role":"user"}]`

// checkBlocked fails unless got, meteor-llm's side of a blocked case, logs that the call was blocked and none
// of its text; it then leaves what stands in for the text out of the comparison with want.
func checkBlocked(t *testing.T, want, got map[string]any) {
	t.Helper()
	if !slices.Contains(blockedCases, t.Name()) {
		return
	}
	litellm, meteor := firstLog(want), firstLog(got)
	if litellm == nil || meteor == nil {
		t.Errorf("no log to compare: litellm %v, meteor-llm %v", want["log"], got["log"])
		return
	}
	if logged := js(meteor["messages"]); logged != blockedMessages {
		t.Errorf("meteor-llm logs the messages of a blocked call as %s", logged)
	}
	if logged := js(got["log"]); strings.Contains(logged, "BLOCKME") {
		t.Errorf("meteor-llm logs the blocked text: %s", logged)
	}
	delete(litellm, "messages")
	delete(meteor, "messages")
	if t.Name() == "TestGuardrails/messages/pre/document-mask" {
		// the document was masked before the request was blocked: the guardrail's answer holds the rest of it
		for _, key := range []string{"output", "outputs"} {
			if text := maskedText(meteor, key); text["text"] != "[blocked by guardrail]" {
				t.Errorf("meteor-llm logs the masked %s of a blocked call as %v", key, text)
			}
			delete(maskedText(litellm, key), "text")
			delete(maskedText(meteor, key), "text")
		}
	}
}

func firstLog(side map[string]any) map[string]any {
	logs, _ := side["log"].([]any)
	if len(logs) == 0 {
		return nil
	}
	log, _ := logs[0].(map[string]any)
	return log
}

// maskedText is the first text a log's first guardrail run answered with under key.
func maskedText(log map[string]any, key string) map[string]any {
	runs, _ := log["guardrail_information"].([]any)
	if len(runs) == 0 {
		return nil
	}
	run, _ := runs[0].(map[string]any)
	response, _ := run["guardrail_response"].(map[string]any)
	texts, _ := response[key].([]any)
	if len(texts) == 0 {
		return nil
	}
	text, _ := texts[0].(map[string]any)
	return text
}
