//go:build compat

package compat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestCallModelInfoLookups makes calls on litellmCalls' and meteorCalls' deployments of base
// models whose info get_model_info asks their servers for, and compares, step by step, what the
// servers are asked and when: between the calls the provider gets (each shown as its method and
// path), with the call's status and cost. The proxy's auth asks for the info of the deployments of
// the group asked for before the call is sent, once each; the cost calculation asks for the base
// model once the answer is in hand, through the same cache, as /v1/models does; a failed lookup is
// asked again a minute later; startup asks for the base model of a custom-priced deployment.
func TestCallModelInfoLookups(t *testing.T) {
	t.Parallel()
	pr := pair{litellmCalls, meteorCalls}
	show := func(model string) reply {
		return reply{Path: "/ollama/api/show", Model: model, Status: http.StatusOK, ContentType: "application/json",
			Body: `{"model_info":{"x.context_length":4096},"template":"{{ .Tools }}"}`}
	}
	lemonade := func(model string) reply {
		return reply{Path: "/lemonade/api/v1/models/" + model, Status: http.StatusOK, ContentType: "application/json",
			Body: `{"context_window":8192,"max_output_tokens":1024}`}
	}
	down := func(model string) reply {
		return reply{Path: "/ollama/api/show", Model: model, Status: http.StatusInternalServerError, ContentType: "application/json", Body: `{"error":"down"}`}
	}
	chatReply := reply{Path: "/v1/chat/completions", Model: "gpt-upstream", Status: http.StatusOK, ContentType: "application/json", Body: openAIChatText}
	chatStream := reply{Path: "/v1/chat/completions", Model: "gpt-upstream", Status: http.StatusOK, ContentType: "text/event-stream", Body: openAIChatStream}
	failed := reply{Path: "/v1/chat/completions", Model: "gpt-fail", Status: http.StatusInternalServerError, ContentType: "application/json", Body: openAIError500}
	responsesReply := reply{Path: "/v1/responses", Status: http.StatusOK, ContentType: "application/json", Body: openAIText}
	messagesReply := reply{Path: "/v1/messages", Status: http.StatusOK, ContentType: "application/json", Body: anthropicText}
	countReply := reply{Path: "/v1/messages/count_tokens", Status: http.StatusOK, ContentType: "application/json", Body: `{"input_tokens":10}`}
	chat := func(model, more string) clientRequest {
		return clientRequest{Path: "/v1/chat/completions", Body: fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]%s}`, model, more)}
	}
	cached := chat("c-down", `,"cache":{"use-cache":true}`)
	jev := reply{Path: "/v1/systemone", Status: http.StatusOK, ContentType: "application/json", Body: jevTierSimple}
	responses := func(model string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: fmt.Sprintf(`{"model":%q,"input":"hi"}`, model)}
	}
	gpt4o := reply{Path: "/v1/chat/completions", Model: "gpt-4o", Status: http.StatusOK, ContentType: "application/json", Body: openAIChatText}
	mini := reply{Path: "/v1/chat/completions", Model: "gpt-4o-mini", Status: http.StatusOK, ContentType: "application/json", Body: openAIChatText}
	miniResponses := reply{Path: "/v1/responses", Model: "gpt-4o-mini", Status: http.StatusOK, ContentType: "application/json", Body: openAIText}
	steps := []struct {
		name    string
		wait    time.Duration
		req     clientRequest
		replies []reply
		// asks is how many lookups LiteLLM is expected to send
		asks int
	}{
		{name: "judged", req: chat("c-mi", ""), replies: []reply{show("c-mi"), chatReply}, asks: 1},
		{name: "judged-once", req: chat("c-mi", ""), replies: []reply{chatReply}},
		{name: "responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"c-mi","input":"hi"}`}, replies: []reply{responsesReply}},
		{name: "params-base", req: chat("c-lp", ""), replies: []reply{chatReply, show("c-lp")}, asks: 1},
		{name: "both-bases", req: chat("c-both", ""), replies: []reply{show("c-both-mi"), chatReply, show("c-both-lp")}, asks: 2},
		{name: "both-bases-responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"c-both","input":"hi"}`}, replies: []reply{responsesReply}},
		{name: "stream", req: chat("c-lm", `,"stream":true`), replies: []reply{chatStream, lemonade("c-lm")}, asks: 1},
		{name: "group", req: chat("c-two", ""), replies: []reply{show("c-two-a"), lemonade("c-two-b"), chatReply}, asks: 2},
		{name: "failed", req: cached, replies: []reply{down("c-down"), chatReply}, asks: 1},
		{name: "failed-hit", req: cached},
		{name: "failed-other", req: chat("c-down2", ""), replies: []reply{down("c-down2"), chatReply}, asks: 1},
		{name: "fallback", req: chat("c-src", `,"num_retries":0`), replies: []reply{show("c-src"), failed, show("c-dst"), chatReply, show("c-dst-lp")}, asks: 3},
		{name: "messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"c-anthropic","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{show("c-anthropic"), messagesReply}, asks: 1},
		{name: "count-tokens", req: clientRequest{Path: "/v1/messages/count_tokens", Body: `{"model":"c-count","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{lemonade("c-count"), countReply}, asks: 1},
		{name: "custom-priced", req: chat("c-custom", ""), replies: []reply{chatReply}},
		{name: "unknown-model", req: chat("c-none", "")},
		{name: "refused-body", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"c-refused"}`}, replies: []reply{show("c-refused")}, asks: 1},
		// a complexity router's first routing decision asks for the base models of its hardest
		// tier's deployments (its savings baseline), in their order; the group it routes to is no
		// fallback, and is not judged: its call is priced under its base model
		{name: "routed", req: chat("a-smart", ""), replies: []reply{lemonade("a-hard"), show("a-two-a"), lemonade("a-two-b"), chatReply, show("a-simple")}, asks: 4},
		{name: "routed-again", req: chat("a-smart", ""), replies: []reply{chatReply}},
		{name: "routed-shared-baseline", req: chat("a-same", ""), replies: []reply{chatReply}},
		// a fallback of the group routed to is judged
		{name: "routed-fallback", req: chat("a-fallback", ""), replies: []reply{show("a-fail"), failed, show("a-fb-target"), chatReply}, asks: 2},
		// the classifier's call is priced under its base model (litellm_params' first) and reads its
		// group's info as it ends; the auth judges neither
		{name: "classifier", req: chat("a-jev", ""), replies: []reply{jev, lemonade("a-cls"), chatReply}, asks: 1},
		{name: "classifier-params-base", req: chat("a-jev-lp", ""), replies: []reply{jev, show("a-cls-lp"), chatReply}, asks: 1},
		{name: "classifier-custom-priced", req: chat("a-jev-cp", ""), replies: []reply{jev, show("a-cls-cp"), chatReply}, asks: 1},
		// a custom tier set's baseline is every tier's, in the order of the config's tiers
		{name: "routed-custom-tiers", req: chat("a-custom", ""), replies: []reply{jev, show("a-cb"), lemonade("a-ca"), chatReply}, asks: 2},
		// the tier's output limit: its model's own row (not its base model's), unless the router
		// is told not to
		{name: "routed-limit", req: chat("a-limit", ""), replies: []reply{gpt4o}},
		{name: "routed-limit-params-base", req: chat("a-limit-lp", ""), replies: []reply{chatReply}},
		{name: "routed-limit-off", req: chat("a-limit-off", ""), replies: []reply{gpt4o}},
		{name: "routed-server-limit", req: chat("a-server-limit", ""), replies: []reply{lemonade("a-lm"), chatReply}, asks: 1},
		{name: "systemone", req: clientRequest{Path: "/v1/systemone", Body: systemOne("s-mi", "")}, replies: []reply{lemonade("s-mi"), jev}, asks: 1},
		{name: "systemone-params-base", req: clientRequest{Path: "/v1/systemone", Body: systemOne("s-lp", "")}, replies: []reply{jev}},
		// a deployment with base models of both: a chat completion is priced under litellm_params',
		// a Responses call under model_info's, a cached answer at nothing
		{name: "priced-chat", req: chat("p-both", ""), replies: []reply{mini}},
		{name: "priced-responses", req: responses("p-both"), replies: []reply{miniResponses}},
		{name: "priced-cached", req: chat("p-both", `,"cache":{"use-cache":true}`), replies: []reply{mini}},
		{name: "priced-cached-hit", req: chat("p-both", `,"cache":{"use-cache":true}`)},
		{name: "priced-params-base-responses", req: responses("p-lp"), replies: []reply{miniResponses}},
		// what startup asked is not in the cache /v1/models reads; a base model no call asked for is
		// asked now
		{name: "listed", req: clientRequest{Method: http.MethodGet, Path: "/v1/models"}, replies: []reply{show("c-custom"), show("s-lp")}, asks: 2},
		// FAILED_MODEL_INFO_LOOKUP_RETRY_SECONDS after the failures, a cached answer and a call
		// priced on their base models ask again
		{name: "retried-hit", wait: 61 * time.Second, req: cached, replies: []reply{down("c-down")}, asks: 1},
		{name: "retried-call", req: chat("c-down2", ""), replies: []reply{chatReply, down("c-down2")}, asks: 1},
	}
	t.Run("startup", func(t *testing.T) {
		// what else the proxies sent at startup (LiteLLM's model discovery) is no lookup
		want, got := onBoth(pr.litellm, pr.meteor, func(p *proxy) []any { return onlyLookups(lookupSequence(p.upstream.requests())) })
		if len(want) != 2 {
			t.Errorf("litellm asked %d servers at startup, not those of the two custom-priced deployments: %v", len(want), want)
		}
		compareLookups(t, map[string]any{"upstream": want}, map[string]any{"upstream": got})
	})
	for _, s := range steps {
		time.Sleep(s.wait)
		t.Run(s.name, func(t *testing.T) {
			want, got := onBoth(pr.litellm, pr.meteor, func(p *proxy) map[string]any { return lookupSnapshot(t, p, s.req, s.replies) })
			if want == nil || got == nil {
				return
			}
			asked := 0
			for _, r := range want["upstream"].([]any) {
				if _, ok := r.(map[string]any); ok {
					asked++
				}
			}
			if asked != s.asks {
				t.Errorf("litellm sent %d lookups, the step expects %d: %v", asked, s.asks, want["upstream"])
			}
			compareLookups(t, want, got)
		})
	}
}

// lookupSnapshot sends req to p with replies scripted: its status and cost, and what its upstream
// got (lookupSequence).
func lookupSnapshot(t *testing.T, p *proxy, req clientRequest, replies []reply) map[string]any {
	t.Helper()
	p.upstream.script(replies...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := p.do(ctx, req)
	if err != nil {
		t.Errorf("%s: %v", p.name, err)
		return nil
	}
	got := p.upstream.requests()
	// the output limit each call of the provider was sent
	limits := []any{}
	for _, r := range got {
		if !strings.HasPrefix(r.Path, "/ollama/") && !strings.HasPrefix(r.Path, "/lemonade/") {
			var b map[string]any
			_ = json.Unmarshal(r.Body, &b)
			limits = append(limits, b["max_tokens"])
		}
	}
	return map[string]any{
		"status":     resp.Status,
		"cost":       resp.Header.Get("x-litellm-response-cost"),
		"upstream":   lookupSequence(got),
		"max_tokens": limits,
	}
}

// lookupSequence is what an upstream got: each model info lookup with its target, credential and
// body; each call of the provider as its method and path.
func lookupSequence(got []received) []any {
	out := []any{}
	for _, r := range got {
		if !strings.HasPrefix(r.Path, "/ollama/") && !strings.HasPrefix(r.Path, "/lemonade/") {
			out = append(out, r.Method+" "+r.Path)
			continue
		}
		var b any
		_ = json.Unmarshal(r.Body, &b)
		out = append(out, map[string]any{"method": r.Method, "target": r.Target, "authorization": r.Header.Get("Authorization"), "body": b})
	}
	return out
}

func compareLookups(t *testing.T, want, got map[string]any) {
	t.Helper()
	if diffs := allowedKnown(t.Name(), diffJSON("$", want, got)); len(diffs) > 0 {
		w, _ := json.Marshal(want)
		g, _ := json.Marshal(got)
		t.Errorf("%d differences (litellm vs meteor-llm):\n%s\nlitellm %s\nmeteor  %s", len(diffs), strings.Join(diffs, "\n"), w, g)
	}
}

func onlyLookups(seq []any) []any {
	out := []any{}
	for _, r := range seq {
		if _, ok := r.(map[string]any); ok {
			out = append(out, r)
		}
	}
	return out
}
