//go:build compat

package compat_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// callAs is a call authenticated with the key, whose log is compared.
func callAs(name, key, path, body string, header map[string]string, replies ...reply) keyStep {
	h := map[string]string{"Authorization": "Bearer " + key}
	maps.Copy(h, header)
	return keyStep{name: name, req: clientRequest{Path: path, Body: body, NoAuth: true, Header: h}, replies: replies, logs: 1}
}

// answered is anthropicText with the message id id, streamed the same of anthropicStream.
func answered(id string) reply {
	return jsonReply(strings.Replace(anthropicText, "msg_up_1", id, 1))
}

func streamed(id string) reply {
	return streamReply(strings.Replace(anthropicStream, "msg_up_3", id, 1))
}

// withoutPing is a stream without its ping, which LiteLLM's mid-stream wrapper sends ahead of the events
// before it on Bedrock (TestBedrockClaude/messages/stream has one).
func withoutPing(stream string) string {
	return strings.Replace(stream, "event: ping\ndata: {\"type\": \"ping\"}\n\n", "", 1)
}

// anthropicNoThread is Anthropic refusing to continue a thread whose previous message is gone.
const anthropicNoThread = `{"type":"error","error":{"type":"not_found_error","message":"message thread not found","details":{"error_code":"thread_not_found"}}}`

func continues(id string) string {
	return fmt.Sprintf(`"thread":{"type":"continue","previous_message_id":%q}`, id)
}

func compares(id string) string {
	return fmt.Sprintf(`"diagnostics":{"previous_message_id":%q}`, id)
}

func inExtraBody(fields string) string { return `"extra_body":{` + fields + `}` }

// TestMessageThreads: a virtual key continues the threads of its own messages alone, and compares with
// its own messages alone (LiteLLM's MessageThreadOwnership).
func TestMessageThreads(t *testing.T) {
	inLane(t, &keysLane)
	const (
		messages  = "/v1/messages"
		chat      = "/v1/chat/completions"
		responses = "/v1/responses"
	)
	alice, bob := keyOf(keyAlice, "alice"), keyOf(keyBob, "bob")
	// owned are the steps after which the message is alice's, made with the beta
	owned := func(id string, beta map[string]string) []keyStep {
		return []keyStep{alice, bob,
			callAs("alice creates", keyAlice, messages, threadMessage("claude-native", createThread), beta, answered(id))}
	}
	runKeyScenarios(t, []keyScenario{
		{name: "native", steps: append(owned("msg_native_1", nil),
			callAs("alice continues", keyAlice, messages, threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_2")),
			callAs("bob continues alice's", keyBob, messages, threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_3")),
			callAs("bob continues what alice continued", keyBob, messages, threadMessage("claude-native", continues("msg_native_2")), nil, answered("msg_native_3")),
			callAs("alice continues no one's", keyAlice, messages, threadMessage("claude-native", continues("msg_native_9")), nil, answered("msg_native_3")),
			callAs("alice continues an empty id", keyAlice, messages, threadMessage("claude-native", continues("")), nil, answered("msg_native_3")),
			callAs("bob asks for no stream of alice's", keyBob, messages, threadMessage("claude-native", `"stream":false,`+continues("msg_native_1")), nil, answered("msg_native_3")),
			callAs("bob streams alice's", keyBob, messages, threadMessage("claude-native", `"stream":true,`+continues("msg_native_1")), nil, streamed("msg_native_3")),
			callAs("the master key continues alice's", masterKey, messages, threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_3")),
			// the first claim wins: an answer with the id alice's message has is not bob's
			callAs("bob is answered with alice's id", keyBob, messages, threadMessage("claude-native", createThread), nil, answered("msg_native_1")),
			callAs("bob continues it", keyBob, messages, threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_3")),
			// a message of a call with neither a thread nor diagnostics is no one's
			callAs("alice asks with no thread", keyAlice, messages, threadMessage("claude-native", `"top_k":5`), nil, answered("msg_native_4")),
			callAs("alice continues it", keyAlice, messages, threadMessage("claude-native", continues("msg_native_4")), nil, answered("msg_native_3")),
		)},
		{name: "stream", steps: []keyStep{alice, bob,
			callAs("alice creates", keyAlice, messages, threadMessage("claude-native", `"stream":true,`+createThread), betas("client-1"), streamed("msg_stream_1")),
			callAs("alice continues", keyAlice, messages, threadMessage("claude-native", `"stream":true,`+continues("msg_stream_1")), nil, streamed("msg_stream_2")),
			callAs("bob continues", keyBob, messages, threadMessage("claude-native", continues("msg_stream_1")), nil, answered("msg_stream_3")),
			callAs("bob continues the second", keyBob, messages, threadMessage("claude-native", continues("msg_stream_2")), nil, answered("msg_stream_3")),
		}},
		{name: "malformed", steps: []keyStep{alice,
			callAs("of a type unknown", keyAlice, messages, threadMessage("claude-native", `"thread":{"type":"new","previous_message_id":"msg_mal_9"}`), nil, answered("msg_mal_1")),
			callAs("with a number for an id", keyAlice, messages, threadMessage("claude-native", `"thread":{"type":"continue","previous_message_id":5}`), nil, answered("msg_mal_2")),
			callAs("with a null id", keyAlice, messages, threadMessage("claude-native", `"thread":{"type":"continue","previous_message_id":null}`), nil, answered("msg_mal_3")),
			callAs("without an id", keyAlice, messages, threadMessage("claude-native", `"thread":{"type":"continue"}`), nil, answered("msg_mal_4")),
			callAs("creating after a message", keyAlice, messages, threadMessage("claude-native", `"thread":{"type":"create","previous_message_id":"msg_mal_9"}`), nil, answered("msg_mal_5")),
			callAs("in an extra_body that is none", keyAlice, messages, threadMessage("claude-native", `"extra_body":"x"`), nil, answered("msg_mal_6")),
		}},
		{name: "betas", steps: append(owned("msg_beta_1", betas("client-1, zeta")),
			callAs("alice continues with none", keyAlice, messages, threadMessage("claude-native", continues("msg_beta_1")), nil, answered("msg_beta_2")),
			callAs("alice continues with hers", keyAlice, messages, threadMessage("claude-native", continues("msg_beta_1")), betas("client-2,zeta"), answered("msg_beta_3")),
			callAs("alice continues what she continued", keyAlice, messages, threadMessage("claude-native", continues("msg_beta_3")), nil, answered("msg_beta_4")),
			// the betas take the place of the deployment's extra_headers
			callAs("alice creates on a deployment with headers", keyAlice, messages, threadMessage("claude-headers", createThread), betas("client-1"), answered("msg_beta_5")),
			callAs("alice continues there", keyAlice, messages, threadMessage("claude-headers", continues("msg_beta_1")), betas("client-3"), answered("msg_beta_6")),
			callAs("alice continues on another", keyAlice, messages, threadMessage("claude-native", continues("msg_beta_5")), nil, answered("msg_beta_7")),
			callAs("alice compares there", keyAlice, messages, threadMessage("claude-headers", compares("msg_beta_1")), nil, answered("msg_beta_8")),
		)},
		{name: "diagnostics", steps: append(owned("msg_diag_1", nil),
			callAs("alice compares", keyAlice, messages, threadMessage("claude-native", compares("msg_diag_1")), nil, answered("msg_diag_2")),
			callAs("bob compares with alice's", keyBob, messages, threadMessage("claude-native", compares("msg_diag_1")), nil, answered("msg_diag_3")),
			callAs("bob compares with what alice compared", keyBob, messages, threadMessage("claude-native", compares("msg_diag_2")), nil, answered("msg_diag_3")),
			callAs("bob compares with no one's", keyBob, messages, threadMessage("claude-native", `"diagnostics":{"previous_message_id":"msg_diag_9","kept":1}`), nil, answered("msg_diag_4")),
			callAs("bob starts comparing", keyBob, messages, threadMessage("claude-native", `"diagnostics":{"previous_message_id":null}`), nil, answered("msg_diag_5")),
			callAs("bob compares and continues alice's", keyBob, messages, threadMessage("claude-native", compares("msg_diag_1")+","+continues("msg_diag_1")), nil, answered("msg_diag_6")),
			callAs("alice compares with bob's", keyAlice, messages, threadMessage("claude-native", `"stream":true,`+compares("msg_diag_4")), nil, streamed("msg_diag_6")),
		)},
		{name: "extra-body", steps: append(owned("msg_extra_1", betas("client-1")),
			callAs("bob continues", keyBob, messages, threadMessage("claude-native", inExtraBody(continues("msg_extra_1"))), nil, answered("msg_extra_2")),
			callAs("alice continues", keyAlice, messages, threadMessage("claude-native", inExtraBody(continues("msg_extra_1"))), nil, answered("msg_extra_3")),
			callAs("bob compares", keyBob, messages, threadMessage("claude-native", inExtraBody(compares("msg_extra_1"))), nil, answered("msg_extra_4")),
			callAs("bob compares with no one's", keyBob, messages, threadMessage("claude-native", inExtraBody(compares("msg_extra_9"))), nil, answered("msg_extra_5")),
			callAs("alice continues what bob compared", keyAlice, messages, threadMessage("claude-native", continues("msg_extra_5")), nil, answered("msg_extra_6")),
			callAs("alice continues hers and no one's", keyAlice, messages, threadMessage("claude-native", continues("msg_extra_1")+","+inExtraBody(continues("msg_extra_9"))), nil, answered("msg_extra_6")),
		)},
		// a thread that is gone from the provider is no failure of the deployment: it does not cool down, as it
		// would by any other 404
		{name: "gone", steps: append(owned("msg_gone_1", nil),
			callAs("alice continues", keyAlice, messages, threadMessage("claude-native", continues("msg_gone_1")), nil, errorReply(http.StatusNotFound, anthropicNoThread, nil)),
			callAs("alice streams", keyAlice, messages, threadMessage("claude-native", `"stream":true,`+continues("msg_gone_1")), nil, errorReply(http.StatusNotFound, anthropicNoThread, nil)),
			callAs("alice starts over", keyAlice, messages, threadMessage("claude-native", createThread), nil, answered("msg_gone_2")),
		)},
		// what the proxy refuses besides, the thread is refused before
		{name: "before", steps: append(owned("msg_before_1", nil),
			callAs("a model unknown", keyBob, messages, threadMessage("no-such-model", continues("msg_before_1")), nil),
			callAs("a message compared, a model unknown", keyBob, messages, threadMessage("no-such-model", compares("msg_before_1")), nil),
			callAs("no max_tokens", keyBob, messages, `{"model":"claude-native","messages":[{"role":"user","content":"hi"}],`+continues("msg_before_1")+`}`, nil),
			callAs("a chat with no messages", keyBob, chat, `{"model":"gpt-mini-chat",`+continues("msg_before_1")+`}`, nil),
			callAs("a chat of a model unknown", keyBob, chat, threadChat("no-such-model", continues("msg_before_1")), nil),
			callAs("a response of a model unknown", keyBob, responses, threadResponse("no-such-model", continues("msg_before_1")), nil),
		)},
		{name: "others", steps: append(owned("msg_other_1", betas("client-1,context-1m-2025-08-07")),
			callAs("bob's chat", keyBob, chat, threadChat("gpt-mini-chat", continues("msg_other_1")), nil),
			callAs("bob's chat compares", keyBob, chat, threadChat("gpt-mini-chat", compares("msg_other_1")), nil),
			callAs("bob's chat streams", keyBob, chat, threadChat("gpt-mini-chat", `"stream":true,`+continues("msg_other_1")), nil),
			callAs("bob's response", keyBob, responses, threadResponse("gpt-native", continues("msg_other_1")), nil),
			callAs("bob's response compares", keyBob, responses, threadResponse("gpt-native", compares("msg_other_1")), nil),
			callAs("bob's response on Azure", keyBob, responses, threadResponse("gpt-azure-v1", inExtraBody(continues("msg_other_1"))), nil),
			callAs("bob's response on Bedrock", keyBob, responses, threadResponse("nova-bedrock", continues("msg_other_1")), nil),
			callAs("bob's message on Bedrock", keyBob, messages, threadMessage("claude-bedrock", continues("msg_other_1")), nil),
			callAs("bob's message on Azure", keyBob, messages, threadMessage("gpt-azure", continues("msg_other_1")), nil),
			callAs("bob's message on OpenAI", keyBob, messages, threadMessage("gpt-native", continues("msg_other_1")), nil),
			callAs("bob's System One call", keyBob, "/v1/systemone", systemOne("jev", ","+continues("msg_other_1")), nil),
			callAs("bob's System One call compares", keyBob, "/v1/systemone", systemOne("jev", `,"stream":true,`+compares("msg_other_1")), nil),
			callAs("alice's response on Anthropic", keyAlice, responses, threadResponse("claude-native", inExtraBody(continues("msg_other_1"))), nil, answered("msg_other_2")),
			callAs("alice's response on OpenAI", keyAlice, responses, threadResponse("gpt-native", inExtraBody(continues("msg_other_1"))), nil, jsonReply(openAIText)),
			callAs("alice's response on Azure", keyAlice, responses, threadResponse("gpt-azure-v1", inExtraBody(continues("msg_other_1"))), nil, jsonReply(openAIText)),
			callAs("alice's response on Bedrock", keyAlice, responses, threadResponse("nova-bedrock", inExtraBody(continues("msg_other_1"))), nil, jsonReply(converseText)),
			callAs("alice's chat on OpenAI", keyAlice, chat, threadChat("gpt-mini-chat", continues("msg_other_1")), nil, jsonReply(openAIChatText)),
			callAs("alice's chat on Azure", keyAlice, chat, threadChat("gpt-azure", continues("msg_other_1")), nil, jsonReply(azureChatText)),
			callAs("alice's chat on Bedrock", keyAlice, chat, threadChat("nova-bedrock", inExtraBody(continues("msg_other_1"))), nil, jsonReply(converseText)),
			callAs("alice's System One call", keyAlice, "/v1/systemone", systemOne("jev", ","+continues("msg_other_1")), nil, jsonReply(jevAnswer)),
		)},
		// a provider that keeps no threads: a new one is served without it with drop_params, and its
		// message is the caller's all the same
		{name: "unsupported", steps: append(owned("msg_none_1", betas("client-1")),
			callAs("alice continues on Bedrock", keyAlice, messages, threadMessage("claude-bedrock", continues("msg_none_1")), nil),
			callAs("alice continues on Converse", keyAlice, messages, threadMessage("nova-bedrock", continues("msg_none_1")), nil),
			callAs("alice continues on Azure", keyAlice, messages, threadMessage("gpt-azure", continues("msg_none_1")), nil),
			callAs("alice continues on OpenAI", keyAlice, messages, threadMessage("gpt-native", continues("msg_none_1")), nil),
			callAs("alice creates on Bedrock", keyAlice, messages, threadMessage("claude-bedrock", createThread), nil),
			callAs("alice creates on Azure", keyAlice, messages, threadMessage("gpt-azure", createThread), nil),
			callAs("alice creates on OpenAI", keyAlice, messages, threadMessage("gpt-native", createThread), nil),
			callAs("alice creates on Bedrock without it", keyAlice, messages, threadMessage("claude-bedrock-invoke", `"drop_params":true,`+createThread), betas("context-1m-2025-08-07"), answered("msg_none_2")),
			callAs("alice continues that", keyAlice, messages, threadMessage("claude-native", continues("msg_none_2")), nil, answered("msg_none_3")),
			callAs("bob continues that", keyBob, messages, threadMessage("claude-native", continues("msg_none_2")), nil),
			callAs("alice streams on Bedrock without it", keyAlice, messages, threadMessage("claude-bedrock", `"stream":true,"drop_params":true,`+createThread), nil,
				reply{Status: http.StatusOK, ContentType: eventStreamType, Body: withoutPing(strings.Replace(anthropicStream, "msg_up_3", "msg_none_4", 1))}),
			callAs("bob continues the stream", keyBob, messages, threadMessage("claude-native", continues("msg_none_4")), nil),
			callAs("alice continues the stream", keyAlice, messages, threadMessage("claude-native", continues("msg_none_4")), nil, answered("msg_none_5")),
			callAs("alice compares on Bedrock without it", keyAlice, messages, threadMessage("claude-bedrock", `"drop_params":true,`+inExtraBody(continues("msg_none_1"))), nil, answered("msg_none_6")),
		)},
		// a hit is of whoever made the message; a message no one owned is the caller's
		{name: "cache", steps: []keyStep{alice, bob,
			cachedAs(keyAlice, messages, threadMessage("claude-native", `"cache":{"use-cache":true},`+createThread), 1, answered("msg_cache_1")),
			cachedAs(keyAlice, messages, threadMessage("claude-native", `"cache":{"use-cache":true},`+createThread), 1),
			callAs("alice continues", keyAlice, messages, threadMessage("claude-native", continues("msg_cache_1")), nil, answered("msg_cache_2")),
			callAs("bob continues", keyBob, messages, threadMessage("claude-native", continues("msg_cache_1")), nil),
		}},
		{name: "ops", steps: append(owned("msg_ops_1", nil), opSteps("msg_ops_1")...)},
	})
}

// opSteps are bob's calls on a response of bob's that name alice's message id: LiteLLM's hooks read the
// body of these calls too.
func opSteps(id string) []keyStep {
	create := callAs("bob's response", keyBob, "/v1/responses", `{"model":"gpt-native","input":"hi"}`, nil, jsonReply(openAIText))
	create.captureID = "RESPONSE"
	steps := []keyStep{create}
	for _, op := range []struct{ method, suffix string }{
		{http.MethodGet, ""}, {http.MethodDelete, ""}, {http.MethodPost, "/cancel"}, {http.MethodGet, "/input_items"},
	} {
		for what, fields := range map[string]string{"continues": continues(id), "compares": compares(id)} {
			st := callAs(op.method+op.suffix+" "+what, keyBob, "/v1/responses/$RESPONSE"+op.suffix, "{"+fields+"}", nil)
			st.req.Method = op.method
			steps = append(steps, st)
		}
	}
	return steps
}

// TestMessageThreadsShareRedis runs LiteLLM and meteor-llm on one Redis: a thread one of them started is
// its key's on the other too, with its betas, and both write the owner alike.
func TestMessageThreadsShareRedis(t *testing.T) {
	inLane(t, &redisLane)
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	send := func(p *proxy, body string, header map[string]string, replies ...reply) (int, []received) {
		p.upstream.script(replies...)
		resp, err := p.do(ctx, clientRequest{Path: "/v1/messages", Body: body, Header: header})
		if err != nil {
			t.Fatalf("%s: %v", p.name, err)
		}
		return resp.Status, p.upstream.requests()
	}
	owners := map[string]string{}
	for _, c := range []struct {
		id       string
		from, to *proxy
	}{
		{"msg_shared_1", litellmRedis, meteorRedis},
		{"msg_shared_2", meteorRedis, litellmRedis},
	} {
		key := "anthropic_message_thread_owner:" + c.id
		if err := rdb.Del(ctx, key).Err(); err != nil {
			t.Fatal(err)
		}
		if status, _ := send(c.from, threadMessage("claude-native", createThread), betas("client-1"), answered(c.id)); status != http.StatusOK {
			t.Fatalf("%s answered %d", c.from.name, status)
		}
		owners[c.from.name] = waitKey(t, rdb, key)
		if ttl := rdb.TTL(ctx, key).Val(); ttl <= 59*time.Minute || ttl > time.Hour {
			t.Errorf("%s: %s expires in %s", c.from.name, key, ttl)
		}
		status, got := send(c.to, threadMessage("claude-native", continues(c.id)), nil, answered(c.id+"_next"))
		if status != http.StatusOK || len(got) != 1 || got[0].Header.Get("anthropic-beta") != "client-1,message-threads-2026-08-12" {
			t.Errorf("%s continued a thread of %s: %d, sent %+v", c.to.name, c.from.name, status, got)
		}
	}
	if a, b := owners[litellmRedis.name], owners[meteorRedis.name]; a != b {
		t.Errorf("litellm wrote %s, meteor-llm %s", a, b)
	}
	// another's: a thread of an owner neither proxy is
	const foreign = "msg_shared_3"
	if err := rdb.Set(ctx, "anthropic_message_thread_owner:"+foreign, `{"owner": "key:another", "anthropic_beta": null}`, time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*proxy{litellmRedis, meteorRedis} {
		if status, got := send(p, threadMessage("claude-native", continues(foreign)), nil, answered("msg_shared_4")); status != http.StatusNotFound || len(got) != 0 {
			t.Errorf("%s answered another's thread %d, after %d calls", p.name, status, len(got))
		}
	}
}
