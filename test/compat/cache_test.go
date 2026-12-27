//go:build compat

package compat_test

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// cachedAs is a call authenticated with the key, through the response cache (cache.use-cache: the
// keys' pair caches only the calls that ask). The step answers with replies when it is a miss.
func cachedAs(key, path, body string, logs int, replies ...reply) keyStep {
	return keyStep{
		name: key[:14] + " " + path + " " + body,
		req: clientRequest{Path: path, Body: body, NoAuth: true,
			Header: map[string]string{"Authorization": "Bearer " + key}},
		replies: replies, logs: logs,
		// the key of an entry is the virtual key's own (LiteLLM's is the request's alone)
		allow: []string{"$.header.x-litellm-cache-key", "$.log[0].cache_key", "$.log[0].hidden_params.cache_key"},
	}
}

// anthropicStreamThinking is a streamed answer that thinks first.
var anthropicStreamThinking = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_9","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me think it over."}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`content_block_start`, `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello  from\nupstream."}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":1}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// anthropicStreamCited is a streamed answer whose text cites a document twice.
var anthropicStreamCited = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_11","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"","citations":[]}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"char_location","cited_text":"Hello","document_index":0,"document_title":"d","start_char_index":0,"end_char_index":5}}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello from upstream."}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"char_location","cited_text":"upstream","document_index":0,"document_title":"d","start_char_index":11,"end_char_index":19}}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// anthropicStreamTwoTools is a streamed answer that calls two tools.
var anthropicStreamTwoTools = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_10","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"output_tokens":1}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_up_10a","name":"get_weather","input":{}}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\": \"Tokyo\"}"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`content_block_start`, `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_up_10b","name":"get_weather","input":{}}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\": \"Osaka\"}"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":1}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":30}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// keyOf makes the key the scenario calls with; what /key/generate answers is TestKeys' to compare.
func keyOf(key, alias string) keyStep {
	s := generate(fmt.Sprintf(`{"key":%q,"key_alias":%q}`, key, alias))
	s.allow = []string{"$.body*"}
	return s
}

func TestResponseCache(t *testing.T) {
	inLane(t, &keysLane)
	responses := func(input, cache string) string {
		return fmt.Sprintf(`{"model":"gpt-mini-chat","input":%q,"cache":{"use-cache":true%s}}`, input, cache)
	}
	chat := `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"cache chat"}],"max_tokens":64,"cache":{"use-cache":true}}`
	messages := `{"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":"cache messages"}],"cache":{"use-cache":true}}`
	translatedTool := `{"model":"claude-sonnet","tools":[` + weatherToolOpenAI + `],"input":"cache tool","stream":true,"cache":{"use-cache":true}}`
	translatedTools := `{"model":"claude-sonnet","tools":[` + weatherToolOpenAI + `],"input":"cache two tools","stream":true,"cache":{"use-cache":true}}`
	translatedThinking := `{"model":"claude-sonnet","input":"cache thinking","stream":true,"cache":{"use-cache":true}}`
	translatedCited := `{"model":"claude-sonnet","input":"cache cited","stream":true,"cache":{"use-cache":true}}`
	converseTraced := `{"model":"claude-bedrock","input":"cache converse trace","stream":true,"cache":{"use-cache":true}}`
	converseBody := `{"model":"claude-bedrock","input":"cache converse stream","stream":true,"cache":{"use-cache":true}}`
	converseTool := `{"model":"claude-bedrock","tools":[` + weatherToolOpenAI + `],"input":"cache converse tool","stream":true,"cache":{"use-cache":true}}`
	alice := keyOf(keyAlice, "alice")
	runKeyScenarios(t, []keyScenario{
		{name: "hit", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", responses("cache hit", ""), 1, jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", responses("cache hit", ""), 1),
			cachedAs(keyAlice, "/v1/chat/completions", chat, 1, jsonReply(openAIChatText)),
			cachedAs(keyAlice, "/v1/chat/completions", chat, 1),
			cachedAs(keyAlice, "/v1/messages", messages, 1, jsonReply(anthropicText)),
			cachedAs(keyAlice, "/v1/messages", messages, 1),
		}},
		{name: "messages-azure", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/messages", `{"model":"gpt-azure","max_tokens":64,"messages":[{"role":"user","content":"cache azure"}],"cache":{"use-cache":true}}`, 1, jsonReply(azureChatText)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"gpt-azure","max_tokens":64,"messages":[{"role":"user","content":"cache azure"}],"cache":{"use-cache":true}}`, 1),
		}},
		{name: "stream", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", `{"model":"gpt-mini-chat","input":"cache stream","stream":true,"cache":{"use-cache":true}}`, 1, streamReply(openAIStream)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"gpt-mini-chat","input":"cache stream","stream":true,"cache":{"use-cache":true}}`, 1),
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"cache stream"}],"stream":true,"stream_options":{"include_usage":true},"cache":{"use-cache":true}}`, 1, streamReply(openAIChatStream)),
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"cache stream"}],"stream":true,"stream_options":{"include_usage":true},"cache":{"use-cache":true}}`, 1),
			// the proxy asks for the usage of every stream: one without include_usage has the same key
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"cache stream"}],"stream":true,"cache":{"use-cache":true}}`, 1),
			cachedAs(keyAlice, "/v1/messages", `{"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":"cache stream"}],"stream":true,"cache":{"use-cache":true}}`, 1, streamReply(anthropicStream)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":"cache stream"}],"stream":true,"cache":{"use-cache":true}}`, 1),
		}},
		// translated: the Responses call answered by an Anthropic deployment
		{name: "responses-anthropic", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-sonnet","input":"cache translated","max_output_tokens":64,"cache":{"use-cache":true}}`, 1, jsonReply(anthropicText)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-sonnet","input":"cache translated","max_output_tokens":64,"cache":{"use-cache":true}}`, 1),
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-sonnet","input":"cache translated stream","max_output_tokens":64,"stream":true,"cache":{"use-cache":true}}`, 1, streamReply(anthropicStream)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-sonnet","input":"cache translated stream","max_output_tokens":64,"stream":true,"cache":{"use-cache":true}}`, 1),
			cachedAs(keyAlice, "/v1/responses", translatedTool, 1, streamReply(anthropicStreamToolUse)),
			cachedAs(keyAlice, "/v1/responses", translatedTool, 1),
			cachedAs(keyAlice, "/v1/responses", translatedTools, 1, streamReply(anthropicStreamTwoTools)),
			cachedAs(keyAlice, "/v1/responses", translatedTools, 1),
		}},
		// and with a thinking block
		{name: "responses-anthropic-thinking", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", translatedThinking, 1, streamReply(anthropicStreamThinking)),
			cachedAs(keyAlice, "/v1/responses", translatedThinking, 1),
		}},
		// and with citations
		{name: "responses-anthropic-cited", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", translatedCited, 1, streamReply(anthropicStreamCited)),
			cachedAs(keyAlice, "/v1/responses", translatedCited, 1),
		}},
		// and by a Bedrock one through Converse
		{name: "responses-bedrock", steps: []keyStep{
			alice,
			cachedAs(keyAlice, "/v1/responses", converseBody, 1, reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}),
			cachedAs(keyAlice, "/v1/responses", converseBody, 1),
			cachedAs(keyAlice, "/v1/responses", converseTraced, 1, reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamTraced}),
			cachedAs(keyAlice, "/v1/responses", converseTraced, 1),
			cachedAs(keyAlice, "/v1/responses", converseTool, 1, reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamToolUse}),
			cachedAs(keyAlice, "/v1/responses", converseTool, 1),
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-bedrock","input":"cache converse","cache":{"use-cache":true}}`, 1, jsonReply(converseText)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"claude-bedrock","input":"cache converse","cache":{"use-cache":true}}`, 1),
		}},
		{name: "router", steps: []keyStep{
			alice,
			// a complexity router classifies each call, then the routed call is looked up: a replayed
			// stream names the router, or, returning the raw model name, what the stored answer names
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"smart","messages":[{"role":"user","content":"cache router"}],"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex), jsonReply(openAIChatText)),
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"smart","messages":[{"role":"user","content":"cache router"}],"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"smart-raw","messages":[{"role":"user","content":"cache router raw"}],"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex), jsonReply(openAIChatText)),
			cachedAs(keyAlice, "/v1/chat/completions", `{"model":"smart-raw","messages":[{"role":"user","content":"cache router raw"}],"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/chat/completions", routerStream("smart", "cache router"), 2, jsonReply(jevTierComplex), streamReply(openAIChatStream)),
			cachedAs(keyAlice, "/v1/chat/completions", routerStream("smart", "cache router"), 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/chat/completions", routerStream("smart-raw", "cache router raw"), 2, jsonReply(jevTierComplex), streamReply(openAIChatStream)),
			cachedAs(keyAlice, "/v1/chat/completions", routerStream("smart-raw", "cache router raw"), 2, jsonReply(jevTierComplex)),
			// the Responses API's, native to the tier
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart","input":"cache router responses smart","cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart","input":"cache router responses smart","cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart-raw","input":"cache router responses smart-raw","cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart-raw","input":"cache router responses smart-raw","cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
		}},
		{name: "router-messages", steps: []keyStep{
			alice,
			// the router's Messages API calls, translated for its OpenAI tier
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart","max_tokens":64,"messages":[{"role":"user","content":"cache router messages smart"}],"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart","max_tokens":64,"messages":[{"role":"user","content":"cache router messages smart"}],"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart-raw","max_tokens":64,"messages":[{"role":"user","content":"cache router messages smart-raw"}],"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart-raw","max_tokens":64,"messages":[{"role":"user","content":"cache router messages smart-raw"}],"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart","max_tokens":64,"messages":[{"role":"user","content":"cache router messages stream"}],"stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), streamReply(openAIStream)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart","max_tokens":64,"messages":[{"role":"user","content":"cache router messages stream"}],"stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart-raw","max_tokens":64,"messages":[{"role":"user","content":"cache router raw"}],"stream":true,"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex), streamReply(openAIStream)),
			cachedAs(keyAlice, "/v1/messages", `{"model":"smart-raw","max_tokens":64,"messages":[{"role":"user","content":"cache router raw"}],"stream":true,"cache":{"use-cache":true}}`, 2,
				jsonReply(jevTierComplex)),
		}},
		{name: "responses-router-stream", steps: []keyStep{
			alice,
			// a replayed Responses stream of the router: LiteLLM names the router in every event, as it
			// does a stream it relays (known_test.go)
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart","input":"cache router responses smart stream","stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), streamReply(openAIStream)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart","input":"cache router responses smart stream","stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart-raw","input":"cache router responses smart-raw stream","stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex), streamReply(openAIStream)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"smart-raw","input":"cache router responses smart-raw stream","stream":true,"cache":{"use-cache":true}}`, 2, jsonReply(jevTierComplex)),
		}},
		{name: "controls", steps: []keyStep{
			alice,
			// not asked for: neither looked up nor stored (default_off)
			cachedAs(keyAlice, "/v1/responses", `{"model":"gpt-mini-chat","input":"cache off"}`, 0, jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", `{"model":"gpt-mini-chat","input":"cache off","cache":{"use-cache":true}}`, 0, jsonReply(openAIText)),
			// no-store: answered, not kept
			cachedAs(keyAlice, "/v1/responses", responses("cache no-store", `,"no-store":true`), 0, jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", responses("cache no-store", ""), 0, jsonReply(openAIText)),
			cachedAs(keyAlice, "/v1/responses", responses("cache no-store", ""), 0),
			// no-cache: asks the provider again, and keeps its answer
			cachedAs(keyAlice, "/v1/responses", responses("cache no-store", `,"no-cache":true`), 0, jsonReply(openAIText)),
			{name: "Cache-Control: no-cache", req: clientRequest{Path: "/v1/responses", Body: responses("cache no-store", ""), NoAuth: true,
				Header: map[string]string{"Authorization": "Bearer " + keyAlice, "Cache-Control": "no-cache"}},
				replies: []reply{jsonReply(openAIText)}},
			// s-maxage: an entry older than it is not served
			cachedAs(keyAlice, "/v1/responses", responses("cache no-store", `,"s-maxage":0`), 0, jsonReply(openAIText)),
		}},
	})
}

// TestResponseCachePerKey: an entry is the key's that made the call. LiteLLM serves it to every key
// (known_test.go): meteor-llm's other key calls the provider.
func TestResponseCachePerKey(t *testing.T) {
	inLane(t, &keysLane)
	body := `{"model":"gpt-mini-chat","input":"cache per key","cache":{"use-cache":true}}`
	runKeyScenarios(t, []keyScenario{
		{name: "per-key", steps: []keyStep{
			keyOf(keyAlice, "alice"),
			keyOf(keyBob, "bob"),
			cachedAs(keyAlice, "/v1/responses", body, 0, jsonReply(openAIText)),
			cachedAs(keyBob, "/v1/responses", body, 0, jsonReply(openAIText)),
		}},
	})
}

// redisCacheCall is what a call through a response cache in Redis did.
type redisCacheCall struct {
	name string
	// status is the answer's; upstream is how often the provider was called: 0 for a hit.
	status, upstream int
	// ttl is how long Redis keeps the call's entry after it, in seconds; 0 when it has none.
	ttl int
}

// cacheEntry is a key of the response cache in Redis (no other key there is a bare SHA-256).
var cacheEntry = regexp.MustCompile(`^[0-9a-f]{64}$`)

// TestResponseCacheRedis: the process's layer over a response cache in Redis keeps an entry for as
// long as LiteLLM's does. Each flow calls the proxies, waits longer than its short ttls while the
// entries of the default ttl live on, and calls again once Redis has lost every entry: what is
// still served is the process's.
func TestResponseCacheRedis(t *testing.T) {
	inLane(t, &redisLane)
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = rdb.Close() })
	apis := []struct {
		name, path, body string
		reply            reply
	}{
		{"chat", "/v1/chat/completions", `"model":"gpt-mini-chat","messages":[{"role":"user","content":%q}]`, jsonReply(openAIChatText)},
		{"chat-stream", "/v1/chat/completions", `"model":"gpt-mini-chat","messages":[{"role":"user","content":%q}],"stream":true`, streamReply(openAIChatStream)},
		{"responses", "/v1/responses", `"model":"gpt-mini-chat","input":%q`, jsonReply(openAIText)},
		{"responses-stream", "/v1/responses", `"model":"gpt-mini-chat","input":%q,"stream":true`, streamReply(openAIStream)},
		{"messages", "/v1/messages", `"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":%q}]`, jsonReply(anthropicText)},
		{"messages-stream", "/v1/messages", `"model":"claude-sonnet","max_tokens":64,"messages":[{"role":"user","content":%q}],"stream":true`, streamReply(anthropicStream)},
	}
	const plain = `"cache":{"use-cache":true}`
	flows := []struct {
		name string
		// before and after are what each call adds to the body, before the entries leave Redis and after.
		before, after []string
	}{
		{"written", []string{plain}, []string{plain, plain}},
		{"copied", []string{plain, plain}, []string{plain}},
		{"ttl", []string{`"cache":{"use-cache":true,"ttl":2}`, plain}, []string{plain}},
		{"rewritten", []string{`"cache":{"use-cache":true,"ttl":2}`, `"cache":{"use-cache":true,"no-cache":true}`}, []string{plain}},
		{"rewritten-ttl", []string{plain, `"cache":{"use-cache":true,"no-cache":true,"ttl":2}`}, []string{plain}},
		{"null-ttl", []string{`"cache":{"use-cache":true,"ttl":null}`}, []string{plain}},
		{"text-ttl", []string{`"cache":{"use-cache":true,"ttl":"1.9"}`}, []string{plain}},
		{"no-ttl", []string{`"cache":{"use-cache":true,"ttl":0}`, plain}, []string{plain}},
		{"unread-ttl", []string{`"cache":{"use-cache":true,"ttl":"soon"}`}, []string{plain}},
		{"body-ttl", []string{`"ttl":2,` + plain, plain}, []string{plain}},
	}
	run := func(p *proxy) []redisCacheCall {
		var calls []redisCacheCall
		ctx := context.Background()
		entries := func() []string {
			keys, err := rdb.Keys(ctx, "*").Result()
			if err != nil {
				t.Fatal(err)
			}
			return slices.DeleteFunc(keys, func(k string) bool { return !cacheEntry.MatchString(k) })
		}
		drop := func() {
			if keys := entries(); len(keys) > 0 {
				rdb.Del(ctx, keys...)
			}
		}
		entry := map[string]string{} // each flow's
		each := func(when string, extras func(i int) []string) {
			for _, api := range apis {
				for i, f := range flows {
					flow := api.name + "/" + f.name
					for n, extra := range extras(i) {
						known := entries()
						p.upstream.script(api.reply)
						resp, err := p.do(ctx, clientRequest{Path: api.path, Body: "{" + fmt.Sprintf(api.body, flow) + "," + extra + "}"})
						if err != nil {
							t.Fatalf("%s: %v", p.name, err)
						}
						c := redisCacheCall{name: fmt.Sprintf("%s %s %d", flow, when, n), status: resp.Status, upstream: len(p.upstream.requests())}
						// the entry is written after the answer
						for deadline := time.Now().Add(400 * time.Millisecond); c.upstream > 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
							if made := slices.DeleteFunc(entries(), func(k string) bool { return slices.Contains(known, k) }); len(made) > 0 {
								entry[flow] = made[0]
								break
							}
						}
						if ttl := rdb.PTTL(ctx, entry[flow]).Val(); ttl > 0 {
							c.ttl = int((ttl + time.Second - 1) / time.Second)
						}
						calls = append(calls, c)
					}
				}
			}
		}
		drop()
		each("before", func(i int) []string { return flows[i].before })
		time.Sleep(2500 * time.Millisecond)
		drop()
		each("after", func(i int) []string { return flows[i].after })
		drop()
		return calls
	}
	want, got := run(litellmRedis), run(meteorRedis)
	for i := range want {
		t.Logf("%+v", want[i])
		if d := want[i].ttl - got[i].ttl; want[i].name == got[i].name && want[i].status == got[i].status && want[i].upstream == got[i].upstream &&
			(want[i].ttl == 0) == (got[i].ttl == 0) && d >= -1 && d <= 1 {
			continue
		}
		t.Errorf("litellm %+v, meteor-llm %+v", want[i], got[i])
	}
	if !slices.ContainsFunc(want, func(c redisCacheCall) bool { return c.upstream == 0 && strings.Contains(c.name, "after") }) {
		t.Error("litellm served nothing from the process")
	}
}

// routerStream is a cached Chat Completions stream of the complexity router model.
func routerStream(model, content string) string {
	return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}],"stream":true,"stream_options":{"include_usage":true},"cache":{"use-cache":true}}`,
		model, content)
}
