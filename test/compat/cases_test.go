//go:build compat

package compat_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// compatCase is one request sent to both proxies.
type compatCase struct {
	name    string
	req     clientRequest
	replies []reply
	// logs is how many generic_api payloads the call logs (0: none are compared, outside a survey).
	logs int
	// drain is how many payloads a proxy (by kind) logs that are not compared: they are waited for, so
	// none arrives after the next case has reset the receiver. A case with drain compares no logs.
	drain map[string]int
	// allow are the JSON paths (path.Match patterns, or prefixes ending in *) where the two may
	// differ, each with the reason in a comment.
	allow []string
	// placeholders replace values that differ by proxy (keys it made, ...) in what is compared.
	placeholders map[string]string
}

// upstreamHeaders are the request headers compared at the upstream.
var upstreamHeaders = []string{"authorization", "api-key", "x-api-key", "anthropic-version", "anthropic-beta", "openai-beta", "content-type", "x-team",
	"typesafe-danger-zone-images", "typesafe-danger-zone-long-context", "x-custom"}

// sigV4Volatile are the parts of a SigV4 Authorization that differ on every request: the date of the
// credential scope and the signature. sigV4SignedHeaders are the headers signed, which the SDKs
// choose (botocore signs fewer than the Go SDK; both are valid signatures).
var (
	sigV4Volatile      = regexp.MustCompile(`(Credential=[^/]+/|Signature=)[0-9a-f]+`)
	sigV4SignedHeaders = regexp.MustCompile(`SignedHeaders=[^,]+`)
)

// ignoredResponseHeaders differ by server, not by behaviour.
var ignoredResponseHeaders = map[string]bool{
	"date": true, "content-length": true, "server": true, "connection": true, "transfer-encoding": true,
	"x-litellm-response-duration-ms": true, "x-litellm-overhead-duration-ms": true,
	"llm_provider-date": true, "llm_provider-content-length": true, "x-litellm-version": true,
}

// snapshot is everything compared for one proxy.
// onBoth runs f on two proxies at once, as each has its own upstream, log receiver and router: neither
// sees the other's requests. f reports a failure with t.Errorf: t.Fatal may only be called from the
// test's own goroutine.
func onBoth[T any](a, b *proxy, f func(*proxy) T) (T, T) {
	var x T
	var wg sync.WaitGroup
	wg.Go(func() { x = f(a) })
	y := f(b)
	wg.Wait()
	return x, y
}

// snapshot runs c on p: nil when its request failed (and the test with it).
func snapshot(t *testing.T, p *proxy, c compatCase) map[string]any {
	t.Helper()
	p.upstream.script(c.replies...)
	p.logs.reset()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := p.do(ctx, c.req)
	if err != nil {
		t.Errorf("%s: %v", p.name, err)
		return nil
	}
	header := map[string]any{}
	for k, vs := range resp.Header {
		k = strings.ToLower(k)
		if k == "x-litellm-call-id" {
			// a fresh id each call: whether the proxy gave the call one is compared
			header[k] = "<present>"
			if strings.Join(vs, "") == "" {
				header[k] = "<empty>"
			}
			continue
		}
		if ignoredResponseHeaders[k] {
			continue
		}
		v := strings.Join(vs, ", ")
		if k == "content-type" {
			v, _, _ = strings.Cut(v, ";")
		}
		header[k] = v
	}
	var upstream []any
	for _, r := range p.upstream.requests() {
		h := map[string]any{}
		for _, k := range upstreamHeaders {
			// a header sent on several lines shows each of them
			if v := strings.Join(r.Header.Values(k), " | "); v != "" {
				if k == "content-type" {
					v, _, _ = strings.Cut(v, ";")
				}
				if k == "authorization" {
					v = sigV4Volatile.ReplaceAllString(v, "$1<volatile>")
					v = sigV4SignedHeaders.ReplaceAllString(v, "SignedHeaders=<by SDK>")
				}
				h[k] = v
			}
		}
		upstream = append(upstream, map[string]any{
			"method": r.Method, "path": r.Path, "query": r.Query, "header": h,
			"body": body(r.Header.Get("Content-Type"), r.Body),
		})
	}
	out := map[string]any{
		"status":   resp.Status,
		"header":   header,
		"body":     body(resp.Header.Get("Content-Type"), resp.Body),
		"upstream": upstream,
	}
	if os.Getenv("COMPAT_SURVEY") != "" {
		// every payload logged until none comes for a while, whatever the case expects
		var logs []any
		for _, l := range byOutcome(p.logs.settle(15*time.Second, 3*time.Second)) {
			logs = append(logs, l)
		}
		if c.drain == nil {
			out["log"] = logs
		}
		if want := c.logs + c.drain[p.kind()]; len(logs) != want {
			t.Errorf("%s logged %d payloads; the case expects %d", p.name, len(logs), want)
		}
	} else if c.logs > 0 {
		var logs []any
		for _, l := range byOutcome(p.logs.wait(c.logs, 15*time.Second)) {
			logs = append(logs, l)
		}
		if c.drain == nil && len(logs) != c.logs {
			// a payload missing on both sides would not show as a difference
			t.Errorf("%s logged %d payloads; the case expects %d", p.name, len(logs), c.logs)
		}
		out["log"] = logs
	}
	if n := c.drain[p.kind()]; n > 0 && os.Getenv("COMPAT_SURVEY") == "" {
		if got := len(p.logs.wait(c.logs+n, 15*time.Second)); got != c.logs+n {
			t.Errorf("%s logged %d payloads; the case expects %d", p.name, got, c.logs+n)
		}
	}
	if c.logs > 0 {
		p.logs.done(t.Name(), c.drain[p.kind()])
	}
	// round-trip so numbers compare the same way on both sides; each proxy's own servers are named
	// the same
	b, _ := json.Marshal(out)
	b = bytes.ReplaceAll(b, []byte(p.upstream.srv.URL), []byte("<upstream>"))
	b = bytes.ReplaceAll(b, []byte(p.logs.srv.URL), []byte("<logs>"))
	// the Host header a client sent the proxy, which LiteLLM logs with a Chat Completions call
	b = bytes.ReplaceAll(b, []byte(strings.TrimPrefix(p.url, "http://")), []byte("<proxy>"))
	for value, placeholder := range c.placeholders {
		b = bytes.ReplaceAll(b, []byte(value), []byte(placeholder))
	}
	v, _ := decode(b)
	return normalize(v).(map[string]any)
}

// byOutcome is payloads ordered by status and then model: each is posted on its own, so a failed
// call's log and its retry's or fallback's can arrive in either order, and the times a proxy logs do
// not follow the order its calls started (LiteLLM's retries keep the first try's startTime). Payloads
// alike in both keep their arrival order.
func byOutcome(payloads []map[string]any) []map[string]any {
	slices.SortStableFunc(payloads, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(text(a, "status"), text(b, "status")), cmp.Compare(text(a, "model"), text(b, "model")))
	})
	return payloads
}

func (pr pair) runCases(t *testing.T, cases []compatCase) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want, got := onBoth(pr.litellm, pr.meteor, func(p *proxy) map[string]any { return snapshot(t, p, c) })
			if want == nil || got == nil {
				return
			}
			if os.Getenv("COMPAT_DUMP") != "" {
				w, _ := json.Marshal(want["body"])
				g, _ := json.Marshal(got["body"])
				t.Logf("litellm %s\nmeteor  %s", w, g)
				w, _ = json.Marshal(want["upstream"])
				g, _ = json.Marshal(got["upstream"])
				t.Logf("litellm upstream %s\nmeteor  upstream %s", w, g)
				w, _ = json.Marshal(want["log"])
				g, _ = json.Marshal(got["log"])
				t.Logf("litellm log %s\nmeteor  log %s", w, g)
			}
			diffs := allowed(diffJSON("$", want, got), c.allow)
			if os.Getenv("COMPAT_LOG_DIFF") != "" {
				w, _ := json.Marshal(want["log"])
				g, _ := json.Marshal(got["log"])
				t.Logf("litellm log %s\nmeteor  log %s", w, g)
				for _, d := range diffs {
					if strings.HasPrefix(d, "$.log") {
						t.Logf("log diff: %s", d)
					}
				}
			}
			diffs = allowedKnown(t.Name(), diffs)
			if len(diffs) > 0 {
				t.Errorf("%d differences (litellm vs meteor-llm):\n%s", len(diffs), strings.Join(diffs, "\n"))
			}
		})
	}
}

func TestNative(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, append([]compatCase{
		{
			name:    "responses/text",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"Say hello","instructions":"Be brief","temperature":0.2}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the response's deployment is in the group asked for: the call stays on it
			name: "responses/previous-response-same-group",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-pair","input":"Say hello","previous_response_id":"` +
				llm.EncodeResponseID("openai", "gpt-pair-b", "resp_prev") + `"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the response's deployment is in another group: the call goes to the group asked for
			name: "responses/previous-response-other-group",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"Say hello","previous_response_id":"` +
				llm.EncodeResponseID("openai", "gpt-pair-b", "resp_prev") + `"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "responses/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(openAIStream)},
			logs:    1,
		},
		{
			name:    "responses/function-call",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"Weather in Tokyo?","tools":[` + weatherToolOpenAI + `],"tool_choice":"auto"}`},
			replies: []reply{jsonReply(openAIFunctionCall)},
		},
		{
			name:    "responses/upstream-400",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"hi","temperature":5}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)},
			logs:    1,
		},
		{
			name:    "messages/text",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":256,"system":"Be brief","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(anthropicText)},
			logs:    1,
		},
		{
			name:    "messages/stream",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(anthropicStream)},
			logs:    1,
		},
		{
			name: "messages/tool-use",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"anthropic-beta": "fine-grained-tool-streaming-2025-05-14"},
				Body: `{"model":"claude-native","max_tokens":256,"tools":[` + weatherToolAnthropic + `],"messages":[{"role":"user","content":"Weather in Tokyo?"}]}`},
			replies: []reply{jsonReply(anthropicToolUse)},
		},
		{
			name:    "messages/upstream-400",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":100000,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, anthropicError400, nil)},
			logs:    1,
		},
		{
			name:    "messages/count-tokens",
			req:     clientRequest{Path: "/v1/messages/count_tokens", Body: `{"model":"claude-native","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(`{"input_tokens":10}`)},
		},
		{
			name: "messages/count-tokens-not-json",
			req:  clientRequest{Path: "/v1/messages/count_tokens", Body: `{not json`},
		},
		{
			name:    "responses/stream-dropped",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(openAIStream, 5, "compat:drop"))},
			logs:    1,
		},
		{
			name:    "messages/stream-dropped",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(anthropicStream, 4, "compat:drop"))},
			logs:    1,
		},
		{
			name:    "responses/stream-stalled",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native-timeout","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(openAIStream, 5, "compat:stall 2500ms"))},
			logs:    1,
		},
		{
			name:    "messages/stream-stalled",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(anthropicStream, 4, "compat:stall 2500ms"))},
			logs:    1,
		},
		{
			name:    "responses/stream-slow",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native-timeout","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(slowStream(openAIStream, 600*time.Millisecond))},
		},
		{
			name:    "messages/stream-slow",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(slowStream(anthropicStream, 400*time.Millisecond))},
			// LiteLLM's stream wrapper holds content_block_start back until the first content delta
			// but sends a ping read on its own at once: with the events read apart, the ping
			// overtakes content_block_start (read together, they keep their order)
			allow: []string{"$.body[1].*", "$.body[2].*"},
		},
	}, countTokensCases()...))
}

// countTokensCases are the counts of POST /v1/messages/count_tokens on an Anthropic deployment: LiteLLM's
// AnthropicTokenCounter rebuilds the request for Anthropic's count_tokens API (with the betas it needs, none of
// the client's headers) and answers with the provider's count, and every failure in its Anthropic envelope.
func countTokensCases() []compatCase {
	counted := []reply{jsonReply(`{"input_tokens":10}`)}
	count := func(name, body string, header map[string]string, replies []reply) compatCase {
		return compatCase{name: "messages/count-tokens-" + name, req: clientRequest{Path: "/v1/messages/count_tokens", Header: header, Body: body}, replies: replies}
	}
	const hi = `"messages":[{"role":"user","content":"hi"}]`
	return []compatCase{
		// only the counted fields are sent; the client's betas, version and headers are not, nor the
		// provider's headers and extra reply fields returned
		count("fields", `{"model":"claude-native","max_tokens":256,"temperature":0.5,"stream":true,"metadata":{"user_id":"u1"},"foo":1,`+
			`"service_tier":"auto","output_format":{"type":"json_schema","schema":{"type":"object"}},"system":"Be brief","tools":[`+weatherToolAnthropic+`],`+
			`"tool_choice":{"type":"auto"},"thinking":{"type":"enabled","budget_tokens":1024},`+hi+`}`,
			map[string]string{"anthropic-beta": "fine-grained-tool-streaming-2025-05-14,oauth-2025-04-20", "anthropic-version": "2023-01-01", "x-custom": "c1"},
			[]reply{{Status: http.StatusOK, ContentType: "application/json", Body: `{"input_tokens":10,"foo":"bar"}`,
				Header: map[string]string{"anthropic-ratelimit-requests-limit": "50", "x-ratelimit-limit-requests": "5", "request-id": "req_1", "retry-after": "1"}}}),
		count("thinking-sonnet", `{"model":"claude-sonnet","thinking":{"type":"enabled","budget_tokens":2048},"tool_choice":{"type":"none"},`+hi+`}`, nil, counted),
		// the options are reshaped into what the model takes, as for a message
		count("thinking-adaptive-sonnet", `{"model":"claude-sonnet","thinking":{"type":"adaptive"},"output_config":{"effort":"low"},`+hi+`}`, nil, counted),
		count("output-config-sonnet", `{"model":"claude-sonnet","output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object"}}},`+hi+`}`, nil, counted),
		count("effort-unknown-sonnet", `{"model":"claude-sonnet","output_config":{"effort":"nope"},`+hi+`}`, nil, nil),
		count("tool-custom-drop-params", `{"model":"claude-native","drop_params":true,"tools":[{"name":"t","input_schema":{"type":"object"},"custom":{"defer_loading":true,"x":1}}],`+hi+`}`, nil, counted),
		count("thinking-disabled", `{"model":"claude-native","thinking":{"type":"disabled"},"context_management":null,`+hi+`}`, nil, counted),
		// thinking display updates and block binding need their betas
		count("thinking-display", `{"model":"claude-sonnet","thinking":{"type":"enabled","budget_tokens":2048,"display":"updates"},`+hi+`}`, nil, counted),
		count("thinking-binding", `{"model":"claude-sonnet","thinking":{"type":"enabled","budget_tokens":2048,"block_binding":"x"},`+hi+`}`, nil, counted),
		// context_management is sent with edits (OpenAI's list form as Anthropic's), with the betas of its
		// edits, and the provider's context_management is answered
		{
			name: "messages/count-tokens-context-management",
			req: clientRequest{Path: "/v1/messages/count_tokens",
				Body: `{"model":"claude-native","context_management":{"edits":[{"type":"clear_tool_uses_20250919"}]},` + hi + `}`},
			replies: []reply{jsonReply(`{"input_tokens":10,"context_management":{"original_input_tokens":12}}`)},
		},
		count("context-management-compact", `{"model":"claude-native","context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_thinking_20251015"}]},`+hi+`}`, nil, counted),
		count("context-management-openai", `{"model":"claude-native","context_management":[{"type":"compaction","compact_threshold":50000}],`+hi+`}`, nil, counted),
		count("context-management-no-edits", `{"model":"claude-native","context_management":{"edits":[]},`+hi+`}`, nil, counted),
		count("context-management-untyped", `{"model":"claude-native","context_management":{"edits":[{"foo":1},"x"]},`+hi+`}`, nil, counted),
		// a signed compaction block and a fallback block need their betas
		count("compaction-block", `{"model":"claude-native","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"compaction","content":"sum","signature":"sig"}]},{"role":"user","content":"again"}]}`, nil, counted),
		count("fallback-block", `{"model":"claude-native","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"fallback","from":"x"},{"type":"text","text":"ok"}]},{"role":"user","content":"again"}]}`, nil, counted),
		// the leading system-role messages are counted through system, after the client's own
		count("system-messages", `{"model":"claude-native","messages":[{"role":"system","content":"S","cache_control":{"type":"ephemeral","ttl":"1h"}},`+
			`{"role":"system","content":[{"type":"text","text":""},{"type":"text","text":"B","cache_control":{"type":"ephemeral","ttl":"2h"}},{"type":"image","x":1}]},`+
			`{"role":"user","content":"hi"},{"role":"system","content":"late"}]}`, nil, counted),
		count("system-and-messages", `{"model":"claude-native","system":"Top","messages":[{"role":"system","content":[{"type":"text","text":"S2"}]},{"role":"user","content":"hi"}]}`, nil, counted),
		count("system-messages-only", `{"model":"claude-native","messages":[{"role":"system","content":"S"}]}`, nil, counted),
		count("system-empty", `{"model":"claude-native","system":"","messages":[{"role":"system","content":""},{"role":"user","content":"hi"}]}`, nil, counted),
		// the blocks are prepared as for /v1/messages: empty texts and unsigned thinking stripped,
		// provider_specific_fields dropped, tool_use ids renamed
		count("blocks", `{"model":"claude-native","tools":[{"name":"t","input_schema":{"type":"object"}}],"messages":[`+
			`{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"hi"}]},`+
			`{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"thinking","thinking":"ok","signature":"s1"},{"type":"text","text":"yo","provider_specific_fields":{"a":1}},{"type":"tool_use","id":"call.1","name":"t","input":{}}]},`+
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call.1","content":"r"}]}]}`, nil, counted),
		count("only-empty-text", `{"model":"claude-native","messages":[{"role":"user","content":[{"type":"text","text":""}]}]}`, nil, counted),
		// image_url blocks become Anthropic's image and document blocks
		count("images", `{"model":"claude-native","tools":[{"name":"t","input_schema":{"type":"object"}}],"messages":[`+
			`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}},{"type":"image_url","image_url":{"url":"data:application/pdf;base64,JVBE","format":"application/pdf"}}]},`+
			`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"t","input":{}}]},`+
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"image_url","image_url":"data:image/jpeg;base64,AAAA","cache_control":{"type":"ephemeral"}}]}]}]}`, nil, counted),
		// a Claude model's custom.defer_loading is hoisted onto the tool
		count("tool-custom", `{"model":"claude-native","tools":[{"name":"t","input_schema":{"type":"object"},"custom":{"defer_loading":true,"x":1}}],"tool_choice":null,`+hi+`}`, nil, counted),
		count("tools-empty", `{"model":"claude-native","tools":[],"system":null,`+hi+`}`, nil, counted),
		// the provider's count as TokenCountResponse reads it
		count("reply-no-count", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"other":1,"context_management":null}`)}),
		count("reply-count-string", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"input_tokens":" 8.00 "}`)}),
		count("reply-count-float", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"input_tokens":7.0}`)}),
		count("reply-count-bool", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"input_tokens":true}`)}),
		count("reply-count-fraction", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"input_tokens":7.5}`)}),
		count("reply-count-null", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`{"input_tokens":null}`)}),
		count("reply-not-object", `{"model":"claude-native",`+hi+`}`, nil, []reply{jsonReply(`[1]`)}),
		count("reply-not-json", `{"model":"claude-native",`+hi+`}`, nil, []reply{{Status: http.StatusOK, ContentType: "application/json", Body: "nope"}}),
		// the provider's errors, in the Anthropic envelope, with none of its headers
		count("upstream-400", `{"model":"claude-native",`+hi+`}`, map[string]string{"x-request-id": "rq-1"}, []reply{errorReply(http.StatusBadRequest, anthropicError400, nil)}),
		count("upstream-429", `{"model":"claude-native",`+hi+`}`, nil,
			[]reply{errorReply(http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, map[string]string{"retry-after": "3"})}),
		count("upstream-529", `{"model":"claude-native",`+hi+`}`, nil, []reply{errorReply(529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, nil)}),
		count("upstream-503", `{"model":"claude-native",`+hi+`}`, nil, []reply{errorReply(http.StatusServiceUnavailable, `{"message":"down"}`, nil)}),
		count("upstream-500-text", `{"model":"claude-native",`+hi+`}`, nil, []reply{{Status: http.StatusInternalServerError, ContentType: "text/plain", Body: "boom"}}),
		count("upstream-503-empty", `{"model":"claude-native",`+hi+`}`, nil, []reply{{Status: http.StatusServiceUnavailable, ContentType: "text/plain"}}),
		count("upstream-201", `{"model":"claude-native",`+hi+`}`, nil, []reply{{Status: http.StatusCreated, ContentType: "application/json", Body: `{"input_tokens":3}`}}),
		// requests refused before any provider is called
		count("no-model", `{`+hi+`}`, nil, nil),
		count("no-messages", `{"model":"claude-native"}`, map[string]string{"x-request-id": "rq-2"}, nil),
		count("empty-messages", `{"model":"claude-native","messages":[]}`, nil, nil),
		count("null-messages", `{"model":"claude-native","messages":null}`, nil, nil),
		count("unknown-model-no-messages", `{"model":"nope"}`, nil, nil),
		count("unknown-model-tools-string", `{"model":"nope","tools":"x",`+hi+`}`, nil, nil),
		count("model-not-string", `{"model":5,`+hi+`}`, nil, nil),
		// a model without a deployment is estimated
		count("unknown-model", `{"model":"nope","system":"Be brief","tools":[`+weatherToolAnthropic+`],"tool_choice":{"type":"tool","name":"get_weather"},"messages":[`+
			`{"role":"user","content":"こんにちは"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get_weather","input":{"city":"Tokyo","at":[1,null]}}]},`+
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"sunny"}]}]}`, nil, nil),
		count("unknown-model-o200k", `{"model":"gpt-9","messages":[{"role":"user","content":"こんにちは、世界"}]}`, nil, nil),
		count("unknown-model-block", `{"model":"nope","messages":[{"role":"user","content":[{"type":"mystery"}]}]}`, nil, nil),
		count("messages-string", `{"model":"claude-native","messages":"hi"}`, nil, nil),
		count("message-not-object", `{"model":"claude-native","messages":["hi"]}`, nil, nil),
		count("tools-object", `{"model":"claude-native","tools":{"a":1},`+hi+`}`, nil, nil),
		count("no-role", `{"model":"claude-native","messages":[{"content":"hi"}]}`, nil, nil),
		count("no-content", `{"model":"claude-native","messages":[{"role":"user"}]}`, nil, nil),
		count("non-string-text", `{"model":"claude-native","messages":[{"role":"user","content":[{"type":"text","text":5}]}]}`, nil, nil),
		count("non-string-system", `{"model":"claude-native","system":[{"type":"text","text":3}],`+hi+`}`, nil, nil),
		count("image-not-data-url", `{"model":"claude-native","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"notadataurl"}}]}]}`, nil, nil),
	}
}

func TestCrossFormat(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name:    "messages-to-openai/text",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"system":"Be brief","messages":[{"role":"user","content":"Say hello"}],"temperature":0.2}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "messages-to-openai/stream",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(openAIStream)},
			logs:    1,
		},
		{
			name: "messages-to-openai/tool-round-trip",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"tools":[` + weatherToolAnthropic + `],"tool_choice":{"type":"auto"},"messages":[` +
				`{"role":"user","content":"Weather in Tokyo?"},` +
				`{"role":"assistant","content":[{"type":"text","text":"Let me check."},{"type":"tool_use","id":"toolu_prev","name":"get_weather","input":{"city":"Osaka"}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_prev","content":"Sunny"},{"type":"text","text":"And Tokyo?"}]}]}`},
			replies: []reply{jsonReply(openAIFunctionCall)},
		},
		{
			name:    "messages-to-openai/stream-tool",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"tools":[` + weatherToolAnthropic + `],"messages":[{"role":"user","content":"Weather in Tokyo?"}],"stream":true}`},
			replies: []reply{streamReply(openAIStreamFunctionCall)},
		},
		{
			name:    "messages-to-openai/upstream-400",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)},
		},
		{
			name:    "responses-to-anthropic/text",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":"Say hello","instructions":"Be brief","max_output_tokens":256,"temperature":0.2}`},
			replies: []reply{jsonReply(anthropicText)},
			logs:    1,
		},
		{
			name:    "responses-to-anthropic/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":"Say hello","stream":true}`},
			replies: []reply{streamReply(anthropicStream)},
			logs:    1,
		},
		{
			name:    "responses-to-anthropic/stream-thinking",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":"Say hello","stream":true}`},
			replies: []reply{streamReply(anthropicStreamThinking)},
			logs:    1,
		},
		{
			name: "responses-to-anthropic/tool-round-trip",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","tools":[` + weatherToolOpenAI + `],"input":[` +
				`{"role":"user","content":"Weather in Tokyo?"},` +
				`{"type":"function_call","call_id":"call_prev","name":"get_weather","arguments":"{\"city\":\"Osaka\"}"},` +
				`{"type":"function_call_output","call_id":"call_prev","output":"Sunny"},` +
				`{"role":"user","content":"And Tokyo?"}]}`},
			replies: []reply{jsonReply(anthropicToolUse)},
		},
		{
			name:    "responses-to-anthropic/stream-tool",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","tools":[` + weatherToolOpenAI + `],"input":"Weather in Tokyo?","stream":true}`},
			replies: []reply{streamReply(anthropicStreamToolUse)},
		},
		{
			// a model with native structured output gets output_format and the beta it needs
			name: "responses-to-anthropic/json-schema",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"claude-sonnet","input":"Say hello","text":{"format":{"type":"json_schema",` +
				`"name":"greeting","schema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}}}}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name:    "responses-to-anthropic/upstream-429",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":"hi"}`},
			replies: slices.Repeat([]reply{errorReply(http.StatusTooManyRequests, anthropicError429, map[string]string{"retry-after": "0"})}, 4),
			// the attempts log their first failure alone
			logs: 1,
		},
		{
			name:    "messages-to-openai/stream-dropped",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(openAIStream, 5, "compat:drop"))},
			logs:    1,
		},
		{
			name:    "responses-to-anthropic/upstream-404",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-missing-claude","input":"hi"}`},
			replies: []reply{errorReply(http.StatusNotFound, anthropicError404, nil)},
			logs:    1,
		},
		{
			name:    "responses-to-anthropic/stream-dropped",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(anthropicStream, 4, "compat:drop"))},
			logs:    1,
		},
		{
			name:    "messages-to-openai/stream-stalled",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-native-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(openAIStream, 5, "compat:stall 2500ms"))},
			logs:    1,
		},
		{
			name:    "responses-to-anthropic/stream-stalled",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native-timeout","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(brokenStream(anthropicStream, 4, "compat:stall 2500ms"))},
			logs:    1,
		},
	})
}

// refusedLog are where the failure log of a call refused for its key differs: LiteLLM logs it
// before reading who sent it and how, meteor-llm logs what the request said (the requester's
// address and user agent, its tags and parameters), to tell who tried a key that is not valid.
var refusedLog = []string{
	"$.log[*].requester_ip_address", "$.log[*].user_agent", "$.log[*].request_tags*",
	"$.log[*].model_parameters*", "$.log[*].metadata.requester_ip_address", "$.log[*].metadata.user_agent",
	"$.log[*].metadata.requester_custom_headers",
}

func TestProxyEdges(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{name: "auth/missing-key", logs: 1, allow: refusedLog, req: clientRequest{Path: "/v1/responses", NoAuth: true, Body: `{"model":"gpt-native","input":"hi"}`}},
		{name: "auth/wrong-key", logs: 1, allow: refusedLog, req: clientRequest{Path: "/v1/messages", NoAuth: true, Header: map[string]string{"x-api-key": "sk-wrong-key-0123456789"}, Body: `{"model":"claude-native","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`}},
		// a credential is masked in the logged headers, LiteLLM's list's and a header named for one, which
		// LiteLLM logs as it came (known_test.go); a count of tokens is logged
		{name: "headers/credentials", logs: 1, req: clientRequest{Path: "/v1/responses", Header: map[string]string{
			"X-Auth-Token": "secret-token", "X-Access-Token": "secret-token", "X-Goog-Api-Key": "secret-key", "X-Max-Tokens": "100"},
			Body: `{"model":"gpt-native","input":"hi"}`}, replies: []reply{jsonReply(openAIText)}},
		{name: "models", req: clientRequest{Method: http.MethodGet, Path: "/v1/models"}},
		{name: "unknown-model/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"nope","input":"hi"}`}, logs: 1},
		{name: "unknown-model/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"nope","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`}, logs: 1},
		{name: "invalid-json", req: clientRequest{Path: "/v1/responses", Body: `{"model":`}, logs: 1},
		{
			name:    "messages/upstream-429",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`},
			replies: slices.Repeat([]reply{errorReply(http.StatusTooManyRequests, anthropicError429, map[string]string{"retry-after": "0"})}, 4),
			// the attempts log their first failure alone
			logs: 1,
		},
	})
}

// TestBedrockClaude compares the Messages API sent to Bedrock's InvokeModel for Claude.
func TestBedrockClaude(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name: "messages/text",
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"anthropic-beta": "context-1m-2025-08-07,files-api-2025-04-14"},
				Body: `{"model":"claude-bedrock","max_tokens":256,"temperature":0.2,"metadata":{"user_id":"u-1"},` +
					`"system":[{"type":"text","text":"Be brief","cache_control":{"type":"ephemeral","scope":"global"}}],` +
					`"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(anthropicText)},
			logs:    1,
		},
		{
			name: "messages/stream",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: anthropicStream}},
			logs:    1,
			// LiteLLM's mid-stream fallback wrapper holds lifecycle events back until the first
			// content delta but sends a ping at once, so the ping overtakes content_block_start
			allow: []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/tool-use",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"anthropic-beta": `["advanced-tool-use-2025-11-20"]`},
				Body: `{"model":"claude-bedrock","max_tokens":256,"tools":[` + weatherToolAnthropic + `],"tool_choice":{"type":"auto"},"messages":[{"role":"user","content":"Weather in Tokyo?"}]}`},
			replies: []reply{jsonReply(anthropicToolUse)},
		},
		{
			name: "messages/cache-ttl",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":[{"type":"text","text":"Say hello","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "messages/upstream-400",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, bedrockError400, bedrockErrorType("ValidationException"))},
			logs:    1,
		},
		{
			name: "messages/context-management",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"},` +
					`{"type":"clear_tool_uses_20250919","trigger":{"type":"input_tokens","value":30000}}]},"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "messages/compaction",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"compaction":{"trigger":{"type":"input_tokens","value":100000}},"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "messages/stream-invocation-metrics",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamInvocationMetrics}},
			logs:    1,
			// as messages/stream: the ping overtakes content_block_start
			allow: []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/refused-speed",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`},
		},
		{
			name: "messages/upstream-503",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{errorReply(http.StatusServiceUnavailable, `{"message":"Bedrock is unavailable"}`, bedrockErrorType("ServiceUnavailableException"))},
		},
		{
			name: "messages/refused-thread-continue",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"thread":{"type":"continue","previous_message_id":"m"},"messages":[{"role":"user","content":"hi"}]}`},
		},
		{
			name: "messages/refused-thread-new",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"thread":{"type":"new"},"messages":[{"role":"user","content":"hi"}]}`},
		},
		{
			name: "messages/stream-stalled",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamStalled}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
			logs:    1,
		},
		{
			name: "messages/stream-dropped",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamDropped}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
			logs:    1,
		},
		{
			name: "messages/stream-slow",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamSlow}},
			logs:    1,
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-exception",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamException}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-model-error",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamModelError}},
		},
		{
			name: "messages/stream-exception-first",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamExceptionFirst}},
		},
		{
			name: "messages/metadata-without-user",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"metadata":{"session":"s-1"},"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "messages/metadata-empty",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"metadata":{},"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			// a deployment on the invoke/ route with extra_headers
			name: "messages/invoke-route-extra-headers",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock-invoke","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "messages/invoke-route-refused-speed",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock-invoke","max_tokens":10,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`},
		},
		{
			name: "messages/stream-undecodable-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamUndecodable}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-truncated-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`{"type":"content_block_delta", "index":0,`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-array-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`[1]`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-nan-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`{"type":"ping","x":NaN}`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-latin1-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream("{\"type\":\"ping\",\"x\":\"\xff\"}")}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-extra-data-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`{"type":"ping"} {"a":"é"}`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-string-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`"x"`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-number-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`1.5`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-null-chunk",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: undecodableStream(`null`)}},
			allow:   []string{"$.body[1].*", "$.body[2].*"},
		},
		{
			name: "messages/stream-undecodable-first",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: eventStreamType, Body: sse(`chunk`, `not json`, `message_stop`, `{"type":"message_stop"}`)}},
		},
		{
			name: "messages/deep-tool-schema",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"tools":[{"name":"deep","input_schema":` + deepSchema(1100) + `}],"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			// the schema inlined into the last user turn is nested deeper than LiteLLM's walk goes (1024 levels)
			name: "messages/deep-output-schema",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","max_tokens":10,"output_format":{"type":"json_schema","schema":` + deepSchema(1100) + `},"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(anthropicText)},
			// the inlined schema has sorted keys (bedrockinvoke's documented deviation); the same
			// schema, all 1100 levels, as checked by decoding both
			allow: []string{"$.upstream[0].body.messages[0].content[1].text"},
		},
		{
			name: "messages/no-max-tokens",
			logs: 1,
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"claude-bedrock","messages":[{"role":"user","content":"hi"}]}`},
		},
	})
}

// TestBedrockConverse: the Responses API on Bedrock deployments goes to Converse, for Claude and for
// a model LiteLLM reaches through Converse alone.
func TestBedrockConverse(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name: "responses-claude/text",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"claude-bedrock","input":"Say hello","instructions":"Be brief","max_output_tokens":256,"temperature":0.2}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "responses-nova/text",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":[{"role":"user","content":"Say hello"}],"top_p":0.9}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "responses-nova/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}},
			logs:    1,
		},
		{
			name:    "responses-nova/stream-trace",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamTraced}},
			logs:    1,
		},
		{
			name: "responses-claude/tool-round-trip",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"claude-bedrock","tools":[` + weatherToolOpenAI + `],"tool_choice":"auto","input":[` +
				`{"role":"user","content":"Weather in Tokyo?"},` +
				`{"type":"function_call","call_id":"call_prev","name":"get_weather","arguments":"{\"city\":\"Osaka\"}"},` +
				`{"type":"function_call_output","call_id":"call_prev","output":"Sunny"},` +
				`{"role":"user","content":"And Tokyo?"}]}`},
			replies: []reply{jsonReply(converseToolUse)},
		},
		{
			name:    "responses-nova/stream-tool",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","tools":[` + weatherToolOpenAI + `],"input":"Weather in Tokyo?","stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamToolUse}},
		},
		{
			name:    "responses-nova/upstream-400",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"hi"}`},
			replies: []reply{errorReply(http.StatusBadRequest, converseError400, bedrockErrorType("ValidationException"))},
			logs:    1,
		},
		{
			name:    "responses-nova/stream-exception",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamThrottled}},
		},
		{
			name:    "responses-nova/stream-error-frame",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamErrorFrame}},
		},
		{
			// a deployment with extra_headers (and an api_base ending in an OpenAI route)
			name:    "responses-nova/extra-headers",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock-timeout","input":"Say hello"}`},
			replies: []reply{jsonReply(converseText)},
		},
		{
			name:    "messages-nova/extra-headers",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock-timeout","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(converseText)},
		},
		{
			name:    "responses-nova/stream-undecodable-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`not json`)}},
		},
		{
			name:    "messages-nova/stream-undecodable-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`not json`)}},
		},
		{
			name:    "responses-nova/stream-array-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`[1]`)}},
		},
		{
			name:    "messages-nova/stream-array-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`[1]`)}},
		},
		{
			name:    "messages-nova/stream-string-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`"x"`)}},
		},
		{
			name:    "messages-nova/stream-null-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`null`)}},
		},
		{
			name:    "messages-nova/stream-number-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`1.5`)}},
		},
		{
			name:    "messages-nova/stream-bool-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith(`true`)}},
		},
		{
			name:    "messages-nova/stream-broken-event",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":10,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamWith("{\"contentBlockIndex\":0,\n \"delta\": {\"text\" \"lo\"}}")}},
		},
		{
			name:    "responses-nova/stream-truncated",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamTruncated}},
		},
		{
			name:    "responses-nova/stream-corrupt",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamCorrupt}},
		},
		{
			// the deployment's api_base ends with bedrock-runtime's OpenAI route
			name:    "responses-nova/stream-stalled",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock-timeout","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamStalled}},
			logs:    1,
		},
		{
			name:    "responses-nova/stream-dropped",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamDropped}},
			logs:    1,
		},
		{
			name: "responses-nova/provider-specific",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"Say hello","top_k":5,"tags":["team-a"],` +
				`"num_retries":0,"custom_field":{"a":1},"client_metadata":{"k":"v"}}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "responses-nova/untranslatable",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"hi","max_tool_calls":3,"moderation":null}`},
			replies: []reply{jsonReply(converseText)},
		},
		{
			name:    "responses-nova/unsupported-chat-param",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"hi","seed":1}`},
			replies: []reply{jsonReply(converseText)},
		},
		{
			name: "messages-nova/text",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"system":"Be brief",` +
				`"messages":[{"role":"user","content":"Say hello"}],"temperature":0.2,"top_k":5}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "messages-nova/stream",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}},
			logs:    1,
		},
		{
			name: "messages-nova/tool-round-trip",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"tools":[` + weatherToolAnthropic + `],` +
				`"tool_choice":{"type":"auto"},"messages":[` +
				`{"role":"user","content":"Weather in Osaka?"},` +
				`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_prev","name":"get_weather","input":{"city":"Osaka"}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_prev","content":"Sunny"},{"type":"text","text":"And Tokyo?"}]}]}`},
			replies: []reply{jsonReply(converseToolUse)},
		},
		{
			name: "messages-nova/stream-tool",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"tools":[` + weatherToolAnthropic + `],` +
				`"messages":[{"role":"user","content":"Weather in Tokyo?"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamToolUse}},
		},
		{
			name:    "messages-nova/stream-exception",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamThrottled}},
		},
		{
			name:    "messages-nova/stream-error-frame",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamErrorFrame}},
		},
		{
			name:    "messages-nova/stream-truncated",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamTruncated}},
		},
		{
			name:    "messages-nova/stream-corrupt",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamCorrupt}},
		},
		{
			// the deployment's api_base ends with bedrock-runtime's OpenAI route
			name:    "messages-nova/stream-stalled",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock-timeout","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamStalled}},
			logs:    1,
		},
		{
			name:    "messages-nova/stream-dropped",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamDropped}},
			logs:    1,
		},
		{
			name:    "messages-nova/upstream-400",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, converseError400, bedrockErrorType("ValidationException"))},
			logs:    1,
		},
		{
			name:    "messages-nova/upstream-500",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, `{"message":"Internal error"}`, bedrockErrorType("InternalServerException"))},
		},
		{
			name:    "messages-nova/upstream-429",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{errorReply(http.StatusTooManyRequests, `{"message":"Too many requests"}`, bedrockErrorType("ThrottlingException"))},
		},
		{
			name:    "responses-nova/upstream-500",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, `{"message":"Internal error"}`, bedrockErrorType("InternalServerException"))},
		},
		{
			name:    "responses-nova/upstream-504",
			logs:    1,
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"nova-bedrock","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusGatewayTimeout, `{"message":"timed out"}`, bedrockErrorType("ModelTimeoutException"))},
		},
		{
			name: "messages-nova/owned-fields",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}],` +
				`"tags":["team-a"],"num_retries":0,"custom_field":{"a":1}}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "messages-nova/unsupported-param",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"nova-bedrock","max_tokens":256,"messages":[{"role":"user","content":"hi"}],"top_p":0.5,"output_config":{"effort":"low"}}`},
			replies: []reply{jsonReply(converseText)},
		},
	})
}

// TestDropParams: a call whose parameters the deployment has no equivalent for is refused, unless
// it drops them: by asking for it, or by coming from a coding agent, which does so by default.
func TestDropParams(t *testing.T) {
	pr := mainPair(t)
	const claudeCode, codex = "claude-cli/2.1.0 (external, cli)", "codex_cli_rs/0.50.0 (Linux; x86_64)"
	messages := func(model, extra string) string {
		return `{"model":"` + model + `",` + extra + `"max_tokens":256,"messages":[{"role":"user","content":"Say hello"}]}`
	}
	pr.runCases(t, []compatCase{
		{
			name: "messages-to-openai/top-k",
			logs: 1,
			req:  clientRequest{Path: "/v1/messages", Body: messages("gpt-native", `"top_k":5,`)},
		},
		{
			name:    "messages-to-openai/top-k-asked-to-drop",
			logs:    1,
			req:     clientRequest{Path: "/v1/messages", Body: messages("gpt-native", `"top_k":5,"drop_params":true,`)},
			replies: []reply{jsonReply(openAIText)},
		},
		{
			name: "messages-to-openai/top-k-claude-code",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"User-Agent": claudeCode},
				Body: messages("gpt-native", `"top_k":5,`)},
			replies: []reply{jsonReply(openAIText)},
		},
		{
			name: "messages-to-openai/top-k-claude-code-keeps-them",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"User-Agent": claudeCode},
				Body: messages("gpt-native", `"top_k":5,"drop_params":false,`)},
		},
		{
			name: "responses-to-anthropic/verbosity",
			logs: 1,
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"claude-native","input":"Say hello","text":{"verbosity":"low"}}`},
		},
		{
			name: "responses-to-anthropic/verbosity-codex",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Header: map[string]string{"User-Agent": codex},
				Body: `{"model":"claude-native","input":"Say hello","text":{"verbosity":"low"}}`},
			replies: []reply{jsonReply(anthropicText)},
		},
		{
			name: "responses-nova/tool-choice-none-codex",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Header: map[string]string{"User-Agent": codex},
				Body: `{"model":"nova-bedrock","tools":[` + weatherToolOpenAI + `],"tool_choice":"none","input":"Say hello"}`},
			replies: []reply{jsonReply(converseText)},
		},
		{
			name: "messages-bedrock-invoke/speed-claude-code",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Header: map[string]string{"User-Agent": claudeCode},
				Body: messages("claude-bedrock-invoke", `"speed":"fast",`)},
			replies: []reply{jsonReply(anthropicText)},
		},
	})
}

// text is payload[key] when it is a string, else "".
func text(payload map[string]any, key string) string {
	s, _ := payload[key].(string)
	return s
}
