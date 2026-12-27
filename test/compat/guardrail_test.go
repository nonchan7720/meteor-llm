//go:build compat

package compat_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// guardrail is a Bedrock guardrail both proxies run when a request names it.
type guardrail struct {
	Name, Mode string
	// Params are further litellm_params of it (lines of YAML).
	Params []string
}

// guardrails are the guardrails of the pair TestGuardrails runs on.
var guardrails = []guardrail{
	{Name: "guard-pre", Mode: "pre_call"},
	{Name: "guard-during", Mode: "during_call"},
	{Name: "guard-post", Mode: "post_call"},
	{Name: "guard-mask", Mode: "post_call", Params: []string{"mask_response_content: true"}},
	{Name: "guard-soft-pre", Mode: "pre_call", Params: []string{"disable_exception_on_block: true"}},
	{Name: "guard-soft-post", Mode: "post_call", Params: []string{"disable_exception_on_block: true"}},
}

// hangUp is the status of a reply of ApplyGuardrail that is none: the connection is closed.
const hangUp = -1

// applyGuardrail answers Bedrock's ApplyGuardrail: with the next reply scripted for it, else (and for
// a reply without a body, which only says how long it takes) with the verdict on the texts it is asked
// about.
func (u *upstream) applyGuardrail(w http.ResponseWriter, r *http.Request, b []byte) {
	u.mu.Lock()
	u.guarded = append(u.guarded, received{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: b})
	var rep reply
	scripted := len(u.guard) > 0
	if scripted {
		rep, u.guard = u.guard[0], u.guard[1:]
	}
	u.mu.Unlock()
	time.Sleep(rep.Delay)
	if rep.Status == hangUp {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if !scripted || rep.Body == "" {
		_, _ = io.WriteString(w, verdict(b))
		return
	}
	for k, v := range rep.Header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(rep.Status)
	_, _ = io.WriteString(w, rep.Body)
}

// verdict is ApplyGuardrail's answer to the request body b: a text with BLOCKME is blocked, MASKME is
// masked as a name, and anything else passes. What an answer is graded against is not checked.
func verdict(b []byte) string {
	var req struct {
		Content []struct {
			Text *struct {
				Text       string   `json:"text"`
				Qualifiers []string `json:"qualifiers"`
			} `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(b, &req)
	var texts []string
	images, chars := 0, 0
	for _, c := range req.Content {
		if c.Text == nil {
			images++
			continue
		}
		if q := c.Text.Qualifiers; len(q) > 0 && !slices.Contains(q, "guard_content") {
			continue // what the answer is graded against
		}
		texts, chars = append(texts, c.Text.Text), chars+len(c.Text.Text)
	}
	coverage := map[string]any{"textCharacters": map[string]any{"guarded": chars, "total": chars}}
	if images > 0 {
		coverage = map[string]any{"images": map[string]any{"guarded": images, "total": images}}
	}
	out := map[string]any{
		"action": "NONE", "actionReason": "No action.", "outputs": []any{}, "assessments": []any{map[string]any{}},
		"guardrailCoverage": coverage,
		"usage": map[string]any{"topicPolicyUnits": 0, "contentPolicyUnits": 1, "wordPolicyUnits": 1,
			"sensitiveInformationPolicyUnits": 1, "sensitiveInformationPolicyFreeUnits": 0, "contextualGroundingPolicyUnits": 0},
	}
	switch all := strings.Join(texts, "\n"); {
	case strings.Contains(all, "BLOCKME"):
		out["action"], out["actionReason"] = "GUARDRAIL_INTERVENED", "Guardrail blocked."
		out["outputs"] = []any{map[string]any{"text": "Sorry, blocked by policy."}}
		out["assessments"] = []any{map[string]any{"wordPolicy": map[string]any{
			"customWords": []any{map[string]any{"match": "BLOCKME", "action": "BLOCKED", "detected": true}}, "managedWordLists": []any{}}}}
	case strings.Contains(all, "MASKME"):
		out["action"], out["actionReason"] = "GUARDRAIL_INTERVENED", "Guardrail masked."
		outputs := make([]any, len(texts))
		for i, t := range texts {
			outputs[i] = map[string]any{"text": strings.ReplaceAll(t, "MASKME", "{NAME}")}
		}
		out["outputs"] = outputs
		out["assessments"] = []any{map[string]any{"sensitiveInformationPolicy": map[string]any{
			"piiEntities": []any{map[string]any{"match": "MASKME", "type": "NAME", "action": "ANONYMIZED", "detected": true}}, "regexes": []any{}}}}
	}
	return js(out)
}

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type obj = map[string]any

// The items of a Responses answer, and the answer itself, whole or as the stream of its events.

func messageItem(texts ...string) obj {
	content := make([]any, len(texts))
	for i, t := range texts {
		content[i] = obj{"type": "output_text", "text": t, "annotations": []any{}, "logprobs": []any{}}
	}
	return obj{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": content}
}

func reasoningItem(summary ...string) obj {
	parts := make([]any, len(summary))
	for i, s := range summary {
		parts[i] = obj{"type": "summary_text", "text": s}
	}
	return obj{"type": "reasoning", "id": "rs_1", "summary": parts}
}

func with(o obj, key string, value any) obj {
	o[key] = value
	return o
}

func responsesAnswer(output ...obj) obj {
	return obj{"id": "resp_guarded", "object": "response", "created_at": 1700000000, "model": "gpt-upstream", "status": "completed",
		"output": output, "parallel_tool_calls": true, "tool_choice": "auto", "tools": []any{},
		"usage": obj{"input_tokens": 5, "output_tokens": 7, "total_tokens": 12,
			"input_tokens_details": obj{"cached_tokens": 0}, "output_tokens_details": obj{"reasoning_tokens": 0}},
		"error": nil, "incomplete_details": nil, "instructions": nil, "metadata": obj{}, "temperature": json.Number("1.0"), "top_p": json.Number("1.0"),
		"max_output_tokens": nil, "previous_response_id": nil, "reasoning": obj{"effort": nil, "summary": nil},
		"text": obj{"format": obj{"type": "text"}}, "truncation": "disabled", "user": nil, "store": true}
}

// halves are the two deltas a text streams in.
func halves(text string) []string { return []string{text[:len(text)/2], text[len(text)/2:]} }

func responsesEvents(output ...obj) reply {
	var events []string
	n := 0
	add := func(typ string, data obj) {
		data["type"], data["sequence_number"] = typ, n
		events = append(events, typ, js(data))
		n++
	}
	opening := responsesAnswer()
	opening["output"], opening["status"], opening["usage"] = []any{}, "in_progress", nil
	add("response.created", obj{"response": opening})
	for i, item := range output {
		opened := obj{"id": item["id"], "type": item["type"]}
		switch item["type"] {
		case "message":
			opened["role"], opened["status"], opened["content"] = "assistant", "in_progress", []any{}
		case "reasoning":
			opened["summary"] = []any{}
		}
		add("response.output_item.added", obj{"output_index": i, "item": opened})
		if item["type"] == "reasoning" {
			for si, p := range item["summary"].([]any) {
				text := p.(obj)["text"].(string)
				at := func() obj { return obj{"output_index": i, "summary_index": si, "item_id": item["id"]} }
				for _, d := range halves(text) {
					add("response.reasoning_summary_text.delta", with(at(), "delta", d))
				}
				add("response.reasoning_summary_text.done", with(at(), "text", text))
				add("response.reasoning_summary_part.done", with(at(), "part", p))
			}
		} else {
			content, _ := item["content"].([]any)
			for ci, p := range content {
				text := p.(obj)["text"].(string)
				at := func() obj { return obj{"output_index": i, "content_index": ci, "item_id": item["id"]} }
				add("response.content_part.added", with(at(), "part", obj{"type": "output_text", "text": "", "annotations": []any{}}))
				for _, d := range halves(text) {
					add("response.output_text.delta", with(at(), "delta", d))
				}
				add("response.output_text.done", with(at(), "text", text))
				add("response.content_part.done", with(at(), "part", p))
			}
		}
		add("response.output_item.done", obj{"output_index": i, "item": item})
	}
	add("response.completed", obj{"response": responsesAnswer(output...)})
	return streamReply(sse(events...))
}

// The Chat Completions answers.

func chatAnswer(messages ...obj) reply {
	choices := make([]any, len(messages))
	for i, m := range messages {
		m["role"] = "assistant"
		if _, ok := m["content"]; !ok {
			m["content"] = nil
		}
		choices[i] = obj{"index": i, "finish_reason": "stop", "message": m}
	}
	return jsonReply(js(obj{"id": "chatcmpl-guarded", "object": "chat.completion", "created": 1700000000, "model": "gpt-upstream",
		"choices": choices, "usage": obj{"prompt_tokens": 5, "completion_tokens": 7, "total_tokens": 12}}))
}

func chatEvents(messages ...obj) reply {
	var b strings.Builder
	chunk := func(choices []any, extra obj) {
		c := obj{"id": "chatcmpl-guarded", "object": "chat.completion.chunk", "created": 1700000000, "model": "gpt-upstream", "choices": choices}
		maps.Copy(c, extra)
		fmt.Fprintf(&b, "data: %s\n\n", js(c))
	}
	delta := func(i int, d obj, finish any) {
		chunk([]any{obj{"index": i, "delta": d, "finish_reason": finish}}, nil)
	}
	for i, m := range messages {
		delta(i, obj{"role": "assistant", "content": ""}, nil)
		for _, k := range []string{"reasoning_content", "content", "refusal"} {
			if text, ok := m[k].(string); ok {
				for _, d := range halves(text) {
					delta(i, obj{k: d}, nil)
				}
			}
		}
		if calls, ok := m["tool_calls"].([]any); ok {
			for j, c := range calls {
				delta(i, obj{"tool_calls": []any{with(c.(obj), "index", j)}}, nil)
			}
		}
		delta(i, obj{}, "stop")
	}
	chunk([]any{}, obj{"usage": obj{"prompt_tokens": 5, "completion_tokens": 7, "total_tokens": 12}})
	b.WriteString("data: [DONE]\n\n")
	return streamReply(b.String())
}

// The Messages answers.

func messagesAnswer(blocks ...obj) obj {
	return obj{"id": "msg_guarded", "type": "message", "role": "assistant", "model": "claude-upstream", "content": blocks,
		"stop_reason": "end_turn", "stop_sequence": nil, "usage": obj{"input_tokens": 5, "output_tokens": 7}}
}

func messagesEvents(blocks ...obj) reply {
	opening := messagesAnswer()
	opening["content"], opening["stop_reason"], opening["usage"] = []any{}, nil, obj{"input_tokens": 5, "output_tokens": 1}
	events := []string{"message_start", js(obj{"type": "message_start", "message": opening})}
	for i, block := range blocks {
		opened, deltas := obj{"type": "text", "text": ""}, []obj{}
		if text, ok := block["text"].(string); ok {
			for _, d := range halves(text) {
				deltas = append(deltas, obj{"type": "text_delta", "text": d})
			}
		} else if input := block["input"]; input != nil {
			opened = with(maps.Clone(block), "input", obj{})
			deltas = append(deltas, obj{"type": "input_json_delta", "partial_json": js(input)})
		} else {
			opened = obj{"type": "thinking", "thinking": "", "signature": ""}
			deltas = append(deltas, obj{"type": "thinking_delta", "thinking": block["thinking"]},
				obj{"type": "signature_delta", "signature": block["signature"]})
		}
		events = append(events, "content_block_start", js(obj{"type": "content_block_start", "index": i, "content_block": opened}))
		for _, d := range deltas {
			events = append(events, "content_block_delta", js(obj{"type": "content_block_delta", "index": i, "delta": d}))
		}
		events = append(events, "content_block_stop", js(obj{"type": "content_block_stop", "index": i}))
	}
	return streamReply(sse(append(events,
		"message_delta", js(obj{"type": "message_delta", "delta": obj{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": obj{"output_tokens": 7}}),
		"message_stop", `{"type":"message_stop"}`)...))
}

func textBlock(text string) obj { return obj{"type": "text", "text": text} }

func thinkingBlock(text string) obj {
	return obj{"type": "thinking", "thinking": text, "signature": "c2lnbmVk"}
}

// guardedCall is a request to path that names the guardrail g; fields are its body's.
func guardedCall(path, g string, fields obj) clientRequest {
	body := obj{"guardrails": []any{g}}
	maps.Copy(body, fields)
	return clientRequest{Path: path, Body: js(body)}
}

func guardedResponses(g string, input any) clientRequest {
	return guardedCall("/v1/responses", g, obj{"model": "gpt-native", "input": input})
}

func guardedChat(g string, messages ...obj) clientRequest {
	return guardedCall("/v1/chat/completions", g, obj{"model": "gpt-native", "messages": messages})
}

func guardedMessages(g string, content any) clientRequest {
	return guardedCall("/v1/messages", g, obj{"model": "claude-native", "max_tokens": 50,
		"messages": []any{obj{"role": "user", "content": content}}})
}

// streamed is req with "stream": true.
func streamed(req clientRequest) clientRequest {
	req.Body = strings.TrimSuffix(req.Body, "}") + `,"stream":true}`
	return req
}

// TestGuardrails compares what a Bedrock guardrail is asked, what it does to the request and to the
// answer, and how it is logged.
func TestGuardrails(t *testing.T) {
	inLane(t, &keysLane)
	hello := obj{"role": "user", "content": "hi"}
	document := func(source obj, more obj) []any {
		block := obj{"type": "document", "source": source}
		maps.Copy(block, more)
		return []any{block, textBlock("q")}
	}
	plain := func(text string) obj { return obj{"type": "text", "media_type": "text/plain", "data": text} }

	// what an answer says, scanned before the client gets it
	type answer struct {
		name       string
		responses  []obj
		chat       []obj
		messages   []obj
		guardrails []string
	}
	every := []string{"guard-post", "guard-mask"}
	var cases []compatCase
	for _, a := range []answer{
		{name: "clean", responses: []obj{messageItem("hello world")}, chat: []obj{{"content": "hello world"}},
			messages: []obj{textBlock("hello world")}},
		{name: "block", responses: []obj{messageItem("bad BLOCKME here")}, chat: []obj{{"content": "bad BLOCKME here"}},
			messages: []obj{textBlock("bad BLOCKME here")}, guardrails: []string{"guard-post", "guard-mask", "guard-soft-post"}},
		{name: "mask", responses: []obj{messageItem("a MASKME b", "second MASKME")}, chat: []obj{{"content": "a MASKME b"}, {"content": "second MASKME"}},
			messages: []obj{textBlock("a MASKME b"), textBlock("second MASKME")}},
		{name: "reasoning-block", responses: []obj{reasoningItem("think BLOCKME"), messageItem("fine")},
			chat:     []obj{{"reasoning_content": "think BLOCKME", "content": "fine"}},
			messages: []obj{thinkingBlock("think BLOCKME"), textBlock("fine")}},
		{name: "reasoning-mask", responses: []obj{reasoningItem("one MASKME", "two", "one MASKME"), messageItem("fine MASKME")},
			chat:     []obj{{"reasoning_content": "one MASKME", "content": "fine MASKME"}},
			messages: []obj{thinkingBlock("one MASKME"), textBlock("fine MASKME")}},
		{name: "refusal-block", chat: []obj{{"refusal": "no BLOCKME"}}},
		{name: "refusal-mask", chat: []obj{{"refusal": "no MASKME"}}},
	} {
		if a.guardrails == nil {
			a.guardrails = every
		}
		for _, g := range a.guardrails {
			at, stream := strings.TrimPrefix(g, "guard-")+"/"+a.name, strings.TrimPrefix(g, "guard-")+"/stream-"+a.name
			if a.responses != nil {
				cases = append(cases,
					compatCase{name: "responses/" + at, req: guardedResponses(g, "hi"), replies: []reply{jsonReply(js(responsesAnswer(a.responses...)))}, logs: 1},
					compatCase{name: "responses/" + stream, req: streamed(guardedResponses(g, "hi")), replies: []reply{responsesEvents(a.responses...)}, logs: 1})
			}
			if a.chat != nil {
				cases = append(cases,
					compatCase{name: "chat/" + at, req: guardedChat(g, hello), replies: []reply{chatAnswer(a.chat...)}, logs: 1},
					compatCase{name: "chat/" + stream, req: streamed(guardedChat(g, hello)), replies: []reply{chatEvents(a.chat...)}, logs: 1})
			}
			if a.messages != nil {
				cases = append(cases,
					compatCase{name: "messages/" + at, req: guardedMessages(g, "hi"), replies: []reply{jsonReply(js(messagesAnswer(a.messages...)))}, logs: 1},
					compatCase{name: "messages/" + stream, req: streamed(guardedMessages(g, "hi")), replies: []reply{messagesEvents(a.messages...)}, logs: 1})
			}
		}
	}
	fine := func(path string) []reply {
		switch path {
		case "responses":
			return []reply{jsonReply(js(responsesAnswer(messageItem("fine"))))}
		case "chat":
			return []reply{chatAnswer(obj{"content": "fine"})}
		}
		return []reply{jsonReply(js(messagesAnswer(textBlock("fine"))))}
	}
	thinkingInContent := with(reasoningItem(), "content", []any{obj{"type": "reasoning_text", "text": "raw BLOCKME"}})
	signed := with(reasoningItem("short"), "encrypted_content", js([]any{thinkingBlock("signed BLOCKME")}))
	cases = append(cases,
		// where else a Responses answer keeps what the model thought
		compatCase{name: "responses/post/reasoning-content", req: guardedResponses("guard-post", "hi"), logs: 1,
			replies: []reply{jsonReply(js(responsesAnswer(thinkingInContent, messageItem("fine"))))}},
		compatCase{name: "responses/post/reasoning-encrypted", req: guardedResponses("guard-post", "hi"), logs: 1,
			replies: []reply{jsonReply(js(responsesAnswer(signed, messageItem("fine"))))}},
		compatCase{name: "responses/post/provider-thinking", req: guardedResponses("guard-post", "hi"), logs: 1,
			replies: []reply{jsonReply(js(with(responsesAnswer(messageItem("fine")), "provider_specific_fields",
				obj{"thinking_blocks": []any{thinkingBlock("kept BLOCKME")}})))}},
		// a tool call is not scanned (LiteLLM does with scan_tool_calls_as_text)
		compatCase{name: "chat/post/tool-call", req: guardedChat("guard-post", hello), logs: 1, replies: []reply{chatAnswer(obj{"tool_calls": []any{
			obj{"id": "call_1", "type": "function", "function": obj{"name": "look", "arguments": `{"q":"BLOCKME"}`}}}})}},
		// a document's title and context, whose text is scanned on its own
		compatCase{name: "messages/pre/document-title", req: guardedMessages("guard-pre", document(plain("doc"), obj{"title": "t BLOCKME", "context": "c"})), logs: 1, replies: fine("messages")},
		compatCase{name: "messages/pre/document-clean", req: guardedMessages("guard-pre", document(plain("doc"), obj{"title": "t", "context": "c"})), logs: 1, replies: fine("messages")},
		compatCase{name: "messages/pre/document-mask", req: guardedMessages("guard-pre", document(plain("doc MASKME"), nil)), logs: 1, replies: fine("messages")},
	)
	// the request, before the call and during it
	for _, g := range []string{"guard-pre", "guard-during"} {
		mode := strings.TrimPrefix(g, "guard-") + "/"
		// LiteLLM's answer to a block during the call says whether the provider answered first: it does
		guard := []reply{{Delay: 300 * time.Millisecond}}
		for _, text := range []string{"clean", "BLOCKME", "MASKME"} {
			name := mode + "input-" + strings.ToLower(text)
			cases = append(cases,
				compatCase{name: "responses/" + name, req: guardedResponses(g, "a "+text), logs: 1, guard: guard, replies: fine("responses")},
				compatCase{name: "chat/" + name, req: guardedChat(g, obj{"role": "system", "content": "s " + text}, obj{"role": "user", "content": []any{textBlock("a " + text)}}), logs: 1, guard: guard, replies: fine("chat")},
				compatCase{name: "messages/" + name, req: guardedMessages(g, []any{textBlock("a " + text)}), logs: 1, guard: guard, replies: fine("messages")})
		}
	}
	pair{litellmDB, meteorDB}.runCases(t, cases)
}
