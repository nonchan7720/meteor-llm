//go:build compat

package compat_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

// onePixel is a PNG as a data URL.
const onePixel = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// TestGuardrailCalls compares the guardrails on the other ways a call goes:
// answered by the cache, refused by the guardrail service, checked by more than one
// guardrail, or a call of the guardrail alone.
func TestGuardrailCalls(t *testing.T) {
	inLane(t, &keysLane)
	hello := obj{"role": "user", "content": "hi"}
	var cases []compatCase
	add := func(name string, req clientRequest, logs int, replies ...reply) {
		cases = append(cases, compatCase{name: name, req: req, logs: logs, replies: replies})
	}

	// what a Messages answer holds besides its text
	search := func(query, title string) []obj {
		return []obj{
			{"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": obj{"query": query}},
			{"type": "web_search_tool_result", "tool_use_id": "srvtoolu_1", "content": []any{obj{"type": "web_search_result",
				"url": "https://example.com/a", "title": title, "encrypted_content": "eA==", "page_age": nil}}},
			textBlock("fine"),
		}
	}
	mcp := func(text string) []obj {
		return []obj{{"type": "mcp_tool_use", "id": "mcptoolu_1", "name": "look", "server_name": "s", "input": obj{}},
			{"type": "mcp_tool_result", "tool_use_id": "mcptoolu_1", "is_error": false, "content": []any{textBlock(text)}}, textBlock("fine")}
	}
	for name, blocks := range map[string][]obj{
		"web-search-query": search("find BLOCKME", "a title"), "web-search-title": search("find", "BLOCKME title"),
		"web-search-mask": search("find", "MASKME title"), "mcp-result": mcp("got BLOCKME"), "mcp-result-mask": mcp("got MASKME"),
	} {
		add("messages/post/"+name, guardedMessages("guard-post", "hi"), 1, jsonReply(js(messagesAnswer(blocks...))))
	}

	// what a request holds besides its text
	toolResult := []any{obj{"role": "user", "content": "q"},
		obj{"role": "assistant", "content": []any{obj{"type": "tool_use", "id": "toolu_1", "name": "f", "input": obj{}}}},
		obj{"role": "user", "content": []any{obj{"type": "tool_result", "tool_use_id": "toolu_1", "content": "got BLOCKME"}}}}
	add("messages/pre/tool-result", guardedCall("/v1/messages", "guard-pre", obj{"model": "claude-native", "max_tokens": 50, "messages": toolResult}), 1)
	output := func(text string) []any {
		return []any{obj{"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
			obj{"type": "function_call_output", "call_id": "c1", "output": text}}
	}
	add("responses/pre/tool-output", guardedResponses("guard-pre", output("got BLOCKME")), 1)
	add("chat/pre/tool-message", guardedChat("guard-pre", hello,
		obj{"role": "assistant", "content": nil, "tool_calls": []any{obj{"id": "c1", "type": "function", "function": obj{"name": "f", "arguments": "{}"}}}},
		obj{"role": "tool", "tool_call_id": "c1", "content": "got BLOCKME"}), 1)
	image := func(url string) obj {
		return obj{"role": "user", "content": []any{textBlock("look"), obj{"type": "image_url", "image_url": obj{"url": url}}}}
	}
	add("chat/pre/image", guardedChat("guard-pre", image(onePixel)), 1, chatAnswer(obj{"content": "fine"}))
	add("chat/pre/image-url", guardedChat("guard-pre", image("https://example.com/cat.png")), 1)
	// an empty text is checked with the others, but Bedrock's masked one is none: the rest cannot be put back
	empty := textBlock("")
	for name, text := range map[string]string{"clean": "hi", "block": "a BLOCKME", "mask": "a MASKME"} {
		content, n := []any{empty, textBlock(text)}, 1
		if name == "mask" {
			n = 0
		}
		var fine [3][]reply
		if name == "clean" {
			fine = [3][]reply{{jsonReply(js(responsesAnswer(messageItem("fine"))))}, {chatAnswer(obj{"content": "fine"})}, {jsonReply(js(messagesAnswer(textBlock("fine"))))}}
		}
		add("responses/pre/empty-"+name, guardedResponses("guard-pre", []any{obj{"role": "user", "content": []any{
			obj{"type": "input_text", "text": ""}, obj{"type": "input_text", "text": text}}}}), n, fine[0]...)
		add("chat/pre/empty-"+name, guardedChat("guard-pre", obj{"role": "system", "content": ""}, obj{"role": "user", "content": content}), n, fine[1]...)
		add("messages/pre/empty-"+name, guardedMessages("guard-pre", []any{obj{"type": "tool_result", "tool_use_id": "toolu_1", "content": ""}, textBlock(text)}), n, fine[2]...)
	}
	add("messages/pre/document-pdf", guardedMessages("guard-pre", []any{obj{"type": "document", "source": obj{
		"type": "base64", "media_type": "application/pdf", "data": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4"))}}, textBlock("q")}), 1)

	// a call the cache answers, whose first call named no guardrail
	for _, c := range []struct{ guard, question, answer string }{
		{"guard-during", "cached BLOCKME", "fine"}, {"guard-post", "cached question", "bad BLOCKME"}, {"guard-mask", "cached masked question", "a MASKME"},
	} {
		at := "cached/" + strings.TrimPrefix(c.guard, "guard-")
		for _, stream := range []bool{false, true} {
			question := c.question
			if stream {
				question, at = question+" stream", at+"-stream"
			}
			pair := func(name string, req clientRequest, answer reply) {
				req.Body = strings.TrimSuffix(req.Body, "}") + `,"cache":{"use-cache":true}}`
				if stream {
					req = streamed(req)
				}
				unguarded := req
				unguarded.Body = strings.Replace(req.Body, `"guardrails":["`+c.guard+`"],`, "", 1)
				add(name+"/store", unguarded, 1, answer)
				hit := compatCase{name: name + "/hit", req: req, logs: 1,
					// the key of an entry is the virtual key's own (LiteLLM's is the request's alone)
					allow: []string{"$.header.x-litellm-cache-key", "$.log[0].cache_key", "$.log[0].hidden_params.cache_key"}}
				if c.guard == "guard-during" {
					// the cache answers before the guardrail does
					hit.guard = []reply{{Delay: 300 * time.Millisecond}}
				}
				cases = append(cases, hit)
			}
			if stream {
				pair(at+"/responses", guardedResponses(c.guard, question), responsesEvents(messageItem(c.answer)))
				pair(at+"/chat", guardedChat(c.guard, obj{"role": "user", "content": question}), chatEvents(obj{"content": c.answer}))
				pair(at+"/messages", guardedMessages(c.guard, question), messagesEvents(textBlock(c.answer)))
				// at a price LiteLLM knows, which it logs for one that is refused
				pair(at+"/chat-priced", guardedCall("/v1/chat/completions", c.guard, obj{"model": "gpt-mini-chat", "messages": []any{obj{"role": "user", "content": question}}}),
					chatEvents(obj{"content": c.answer}))
				continue
			}
			pair(at+"/responses", guardedResponses(c.guard, question), jsonReply(js(responsesAnswer(messageItem(c.answer)))))
			pair(at+"/chat", guardedChat(c.guard, obj{"role": "user", "content": question}), chatAnswer(obj{"content": c.answer}))
			pair(at+"/messages", guardedMessages(c.guard, question), jsonReply(js(messagesAnswer(textBlock(c.answer)))))
		}
	}

	// a guardrail service that does not answer with a verdict
	denied := reply{Status: http.StatusForbidden, Body: `{"message":"denied"}`}
	for _, service := range []struct {
		name, guard string
		answer      reply
	}{
		{"denied", "guard-pre", denied}, {"denied", "guard-post", denied},
		{"down", "guard-pre", reply{Status: hangUp}}, {"down", "guard-during", reply{Status: hangUp, Delay: 300 * time.Millisecond}},
		{"down", "guard-post", reply{Status: hangUp}},
	} {
		g := service.guard
		at := strings.TrimPrefix(g, "guard-") + "/" + service.name
		for _, c := range []compatCase{
			{name: "responses/" + at, req: guardedResponses(g, "hi"), replies: []reply{jsonReply(js(responsesAnswer(messageItem("fine"))))}},
			{name: "chat/" + at, req: guardedChat(g, hello), replies: []reply{chatAnswer(obj{"content": "fine"})}},
			{name: "messages/" + at, req: guardedMessages(g, "hi"), replies: []reply{jsonReply(js(messagesAnswer(textBlock("fine"))))}},
			{name: "responses/" + at + "-stream", req: streamed(guardedResponses(g, "hi")), replies: []reply{responsesEvents(messageItem("fine"))}},
			{name: "chat/" + at + "-stream", req: streamed(guardedChat(g, hello)), replies: []reply{chatEvents(obj{"content": "fine"})}},
			{name: "messages/" + at + "-stream", req: streamed(guardedMessages(g, "hi")), replies: []reply{messagesEvents(textBlock("fine"))}},
		} {
			c.guard, c.logs = []reply{service.answer}, 1
			if service.name == "down" && g != "guard-post" {
				// LiteLLM logs none of a request it could not have checked
				c.logs = 0
			}
			if g == "guard-pre" {
				c.replies = nil
			}
			cases = append(cases, c)
		}
	}

	// what is masked of a call whose provider quotes it in its error
	quoted := func(body string) reply {
		// the guardrail answers first
		return reply{Status: http.StatusBadRequest, Delay: 300 * time.Millisecond, Body: body}
	}
	masked := obj{"role": "user", "content": "a MASKME"}
	add("responses/during/quoted", guardedResponses("guard-during", "a MASKME"), 1,
		quoted(`{"error":{"message":"cannot read a MASKME","type":"invalid_request_error","param":null,"code":"400"}}`))
	add("chat/during/quoted", guardedChat("guard-during", masked), 1,
		quoted(`{"error":{"message":"cannot read a MASKME","type":"invalid_request_error"}}`))
	add("messages/during/quoted", guardedMessages("guard-during", "a MASKME"), 1,
		quoted(`{"type":"error","error":{"type":"invalid_request_error","message":"cannot read a MASKME"}}`))

	// a block answered as the model's reply. LiteLLM logs none of a request blocked so; the proxy does, as a
	// success (a decision of its own), so the logs are waited for, not compared
	for name, req := range map[string]clientRequest{
		"responses": guardedResponses("guard-soft-pre", "a BLOCKME"), "chat": guardedChat("guard-soft-pre", obj{"role": "user", "content": "a BLOCKME"}),
		"messages": guardedMessages("guard-soft-pre", "a BLOCKME"),
	} {
		cases = append(cases, compatCase{name: name + "/soft-pre/block", req: req, drain: map[string]int{"meteor-llm": 1}})
	}

	// more than one guardrail, one of them unknown
	named := func(names ...any) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: js(obj{"model": "gpt-native", "input": "hi", "guardrails": names})}
	}
	add("responses/named/two", named("guard-post", "guard-pre"), 1, jsonReply(js(responsesAnswer(messageItem("fine")))))
	add("responses/named/unknown", named("guard-pre", "nope"), 1, jsonReply(js(responsesAnswer(messageItem("fine")))))

	// System One calls are not scanned
	add("systemone/pre", clientRequest{Path: "/v1/systemone", Body: js(obj{"model": "jev", "state": "BLOCKME", "guardrails": []any{"guard-pre"},
		"questions": obj{"q": obj{"type": "noul", "instructions": "BLOCKME?"}}})}, 1,
		jsonReply(`{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.25}},"usage":{"input_tokens":42,"output_tokens":1}}`))

	// the guardrail alone
	apply := func(name string, logs int, body obj) {
		add("apply/"+name, clientRequest{Path: "/guardrails/apply_guardrail", Body: js(body)}, logs)
	}
	for _, text := range []string{"clean", "MASKME"} {
		apply(strings.ToLower(text), 1, obj{"guardrail_name": "guard-pre", "text": "a " + text})
		apply(strings.ToLower(text)+"-native", 1, obj{"guardrail_name": "guard-pre", "text": "a " + text, "response_format": "native"})
	}
	apply("response", 1, obj{"guardrail_name": "guard-post", "text": "a MASKME"})
	apply("messages", 1, obj{"guardrail_name": "guard-pre", "text": "a clean", "messages": []any{hello}})
	apply("image", 1, obj{"guardrail_name": "guard-pre", "images": []any{onePixel}})
	apply("image-text", 1, obj{"guardrail_name": "guard-pre", "text": "a clean", "images": []any{onePixel}})
	apply("image-url", 1, obj{"guardrail_name": "guard-pre", "images": []any{"https://example.com/cat.png"}})
	apply("empty", 1, obj{"guardrail_name": "guard-pre", "text": ""})
	apply("empty-native", 1, obj{"guardrail_name": "guard-pre", "text": "", "response_format": "native"})
	// refused before it checks anything
	apply("bad-entity", 0, obj{"guardrail_name": "guard-pre", "text": "hi", "entities": []any{"US_SSN", "nope"}, "language": 1})
	apply("unknown", 0, obj{"guardrail_name": "nope", "text": "hi"})
	apply("no-name", 0, obj{"text": "hi"})
	apply("no-text", 0, obj{"guardrail_name": "guard-pre"})
	apply("bad-format", 0, obj{"guardrail_name": "guard-pre", "text": "hi", "response_format": "xml"})
	apply("two-images", 0, obj{"guardrail_name": "guard-pre", "images": []any{onePixel, onePixel}})

	pair{litellmDB, meteorDB}.runCases(t, cases)
}

// TestGuardrailLogs compares a guardrail that checks what is logged (logging_only), on proxies of its own:
// it checks every call of a proxy.
func TestGuardrailLogs(t *testing.T) {
	t.Parallel()
	guards := []guardrail{{Name: "guard-log", Mode: "logging_only"}, {Name: "guard-list", Mode: "[post_call]"}}
	dir := t.TempDir()
	bin, err := buildMeteor(dir)
	if err != nil {
		t.Fatal(err)
	}
	logs := pair{newProxy("litellm-logs", ""), newProxy("meteor-llm-logs", "")}
	for p, start := range map[*proxy]func() (func(), error){
		logs.litellm: func() (func(), error) { return startLiteLLM(dir, logs.litellm) },
		logs.meteor:  func() (func(), error) { return startMeteor(dir, bin, logs.meteor) },
	} {
		t.Cleanup(p.close)
		p.guardrails = guards
		stop, err := start()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
	}
	var cases []compatCase
	add := func(name string, req clientRequest, r reply) {
		cases = append(cases, compatCase{name: name, req: req, logs: 1, replies: []reply{r}})
	}
	for name, text := range map[string]string{"clean": "hello", "maskme": "a MASKME"} {
		said := obj{"role": "user", "content": text}
		add("responses/"+name, guardedResponses("guard-log", text), jsonReply(js(responsesAnswer(messageItem(text)))))
		add("chat/"+name, guardedChat("guard-log", said), chatAnswer(obj{"content": text}))
		add("messages/"+name, guardedMessages("guard-log", text), jsonReply(js(messagesAnswer(textBlock(text)))))
		add("responses/stream-"+name, streamed(guardedResponses("guard-log", text)), responsesEvents(messageItem(text)))
		add("chat/stream-"+name, streamed(guardedChat("guard-log", said)), chatEvents(obj{"content": text}))
		add("messages/stream-"+name, streamed(guardedMessages("guard-log", text)), messagesEvents(textBlock(text)))
	}
	// a call of a guardrail alone is checked too, as the JSON that is logged of it; one with a list of one mode
	// is not told as that mode is
	for name, body := range map[string]obj{
		"clean":  {"guardrail_name": "guard-log", "text": "hello"},
		"list":   {"guardrail_name": "guard-list", "text": "hello"},
		"output": {"guardrail_name": "guard-list", "text": "hello", "input_type": "response"},
		"empty":  {"guardrail_name": "guard-log", "text": ""},
	} {
		cases = append(cases, compatCase{name: "apply/" + name, logs: 1, req: clientRequest{Path: "/guardrails/apply_guardrail", Body: js(body)}})
	}
	// the error names the mode as the config writes it
	cases = append(cases, compatCase{name: "apply/block", logs: 1,
		req: clientRequest{Path: "/guardrails/apply_guardrail", Body: js(obj{"guardrail_name": "guard-list", "text": "a BLOCKME"})}})
	add("chat/list-block", guardedChat("guard-list", obj{"role": "user", "content": "hello"}), chatAnswer(obj{"content": "a BLOCKME"}))
	// a call that the guardrail refuses once it is over
	said := obj{"role": "user", "content": "a BLOCKME"}
	add("responses/block", guardedResponses("guard-log", "a BLOCKME"), jsonReply(js(responsesAnswer(messageItem("hello")))))
	add("chat/block", guardedChat("guard-log", said), chatAnswer(obj{"content": "hello"}))
	add("messages/block", guardedMessages("guard-log", "a BLOCKME"), jsonReply(js(messagesAnswer(textBlock("hello")))))
	add("chat/answer-block", guardedChat("guard-log", obj{"role": "user", "content": "hello"}), chatAnswer(obj{"content": "a BLOCKME"}))
	logs.runCases(t, cases)
}
