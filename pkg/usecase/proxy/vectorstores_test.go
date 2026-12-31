package proxy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// A request that names a vector store its key does not list is sent nowhere, whichever API and field names it.
func TestVectorStoresOfAKey(t *testing.T) {
	t.Parallel()
	granted := hook.UserAPIKeyAuth{APIKeyHash: "granted", VirtualKey: true, VectorStores: []string{"vs_1"}}
	other := hook.UserAPIKeyAuth{APIKeyHash: "other", VirtualKey: true, VectorStores: []string{"vs_2"}}
	none := hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}
	const search = `"tools":[{"type":"file_search","vector_store_ids":["vs_1"]}]`
	for _, open := range []bool{false, true} {
		e := newOwnedEnv(t, nil, proxy.WithVectorStores(responseid.VectorStores{Open: open}))
		for _, c := range []struct {
			ct   hook.CallType
			body string
		}{
			{hook.CallTypeResponses, `{"model":"gpt","input":"x",` + search + `}`},
			{hook.CallTypeResponses, `{"model":"gpt","input":"x","extra_body":{` + search + `}}`},
			{hook.CallTypeResponses, `{"model":"gpt","input":"x","fallbacks":[{"model":"gpt",` + search + `}]}`},
			{hook.CallTypeResponses, `{"model":"gpt","input":"x","fallbacks":[{"model":"gpt","extra_body":{` + search + `}}]}`},
			{hook.CallTypeResponses, `{"model":"no-such-model","input":"x",` + search + `}`},
			{hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":"x"}],` + search + `}`},
			{hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"x"}],` + search + `}`},
			{hook.CallTypeAnthropicCountTokens, `{"model":"claude","messages":[{"role":"user","content":"x"}],` + search + `}`},
		} {
			for _, who := range []hook.UserAPIKeyAuth{granted, other, none, adminKey} {
				before := e.sent()
				w, err := e.asks(t, c.ct, who, c.body)
				refusal, _ := errors.AsType[*hook.ProxyError](err)
				denied := refusal != nil && refusal.StatusCode == 401 && refusal.Type == "key_vector_store_access_denied"
				if want := who.APIKeyHash == "other" || who.APIKeyHash == "none" && !open; denied != want || denied && e.sent() != before {
					t.Errorf("open %v: %s: %s: err = %v", open, who.APIKeyHash, c.body, err)
				} else if id := w.Header().Get("x-litellm-call-id"); denied && !strings.Contains(c.body, "fallbacks") && id != "" {
					t.Errorf("open %v: %s: %s: refused as a key, with the call id %q", open, who.APIKeyHash, c.body, id)
				}
			}
		}
	}
}

// What is sent is checked as the provider gets it: Azure's gets the fields of a tool's function in the tool.
func TestVectorStoresAzureIsSent(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{
		`{"type":"x_tool_use","function":{"type":"file_search","vector_store_ids":["vs_1"]}}`,
		`{"type":"code_execution_output","function":{"type":"file_search","vector_store_ids":["vs_1"]}}`,
		// seen only once the type is raised
		`{"type":"tool_use","input":{"vector_store_ids":["vs_1"]},"function":{"type":"file_search"}}`,
	} {
		e := newEnvOf(t, azureDeployments)
		e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithVectorStores(responseid.VectorStores{}))
		for _, auth := range []hook.UserAPIKeyAuth{{APIKeyHash: "none", VirtualKey: true}, {APIKeyHash: "other", VirtualKey: true, VectorStores: []string{"vs_2"}}} {
			_, err := (&ownedEnv{e}).as(auth, `{"type":"x_tool_use","model":"gpt-az","input":"x","tools":[`+tool+`]}`)
			if refusal, _ := errors.AsType[*hook.ProxyError](err); refusal == nil || refusal.Type != "key_vector_store_access_denied" || (&ownedEnv{e}).sent() != 0 {
				t.Errorf("%s: %s: %v", auth.APIKeyHash, tool, err)
			}
		}
	}
}

// The arguments of a call sent to Converse are any names.
func TestVectorStoresOfConverse(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil, proxy.WithVectorStores(responseid.VectorStores{}))
	e.gw.reply = reply(200, "application/json", `{"output":{"message":{"role":"assistant","content":[{"text":"a"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`)
	body := `{"model":"bedrock-nova","max_tokens":9,"tools":[{"name":"f","input_schema":{"type":"object","properties":{}}}],"messages":[{"role":"user","content":"x"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{"vector_store_ids":["x"]}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}]}`
	if _, err := e.asks(t, hook.CallTypeAnthropicMessages, hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}, body); err != nil {
		t.Error(err)
	}
}

// What a System One call has is its client's own data, whatever its names are, but in the fields LiteLLM reads of every
// request.
func TestVectorStoresOfSystemOne(t *testing.T) {
	t.Parallel()
	jev := llm.NewDeployments([]llm.Deployment{{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "k"}})
	answer := reply(200, "application/json", `{"model":"jev-1","answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1,"output_tokens":1}}`)
	const own = `"state":{"event":{"vector_store_id":"x"},"vector_store_ids":"vs_123"},"questions":{"q":{"type":"noul","instructions":"yes?"}}`
	for _, who := range []hook.UserAPIKeyAuth{{APIKeyHash: "none", VirtualKey: true}, adminKey} {
		for _, body := range []string{`{"model":"jev",` + own + `}`, `{"model":"jev",` + own + `,"fallbacks":[{"model":"jev",` + own + `}]}`} {
			e := &ownedEnv{newEnvOf(t, jev)}
			e.svc = proxy.New(jev, e.gw, nil, e.cbs, proxy.WithVectorStores(responseid.VectorStores{}))
			e.gw.reply = answer
			if _, err := e.asks(t, hook.CallTypeSystemOne, who, body); err != nil || e.sent() != 1 {
				t.Errorf("%s: %s: sent %d times, %v", who.APIKeyHash, body, e.sent(), err)
			}
		}
	}
	// open: a key without a list may name any there
	for fields, status := range map[string]struct{ none, lists, open, openLists, admin int }{
		`"vector_store_ids":["vs_2"]`:                                                   {401, 401, 0, 401, 0},
		`"vector_store_ids":["vs_1"]`:                                                   {401, 0, 0, 0, 0},
		`"vector_store_ids":"vs_2"`:                                                     {400, 400, 0, 401, 400},
		`"vector_store_ids":["vs_1",1]`:                                                 {400, 400, 0, 400, 400},
		`"tools":[{"type":"file_search","vector_store_ids":["vs_2"]}]`:                  {401, 401, 0, 401, 0},
		`"tools":[{"vector_store_ids":"vs_2"}]`:                                         {400, 400, 0, 401, 400},
		`"retrieval_config":{"vector_store_id":"vs_2"}`:                                 {401, 401, 0, 401, 0},
		`"input":[{"type":"additional_tools","tools":[{"vector_store_ids":["vs_2"]}]}]`: {401, 401, 0, 401, 0},
		`"tool_resources":{"file_search":{"vector_store_ids":["vs_2"]}}`:                {},
		`"extra_body":{"vector_store_ids":["vs_2"]}`:                                    {},
		`"fallbacks":[{"model":"jev","vector_store_ids":["vs_2"]}]`:                     {},
	} {
		none, lists := hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}, hook.UserAPIKeyAuth{APIKeyHash: "lists", VirtualKey: true, VectorStores: []string{"vs_1"}}
		for _, c := range []struct {
			who  hook.UserAPIKeyAuth
			open bool
			want int
		}{{none, false, status.none}, {lists, false, status.lists}, {none, true, status.open}, {lists, true, status.openLists}, {adminKey, false, status.admin}} {
			e := &ownedEnv{newEnvOf(t, jev)}
			e.svc = proxy.New(jev, e.gw, nil, e.cbs, proxy.WithVectorStores(responseid.VectorStores{Open: c.open}))
			e.gw.reply = answer
			_, err := e.asks(t, hook.CallTypeSystemOne, c.who, `{"model":"jev","state":"x","questions":{"q":{"type":"noul","instructions":"yes?"}},`+fields+`}`)
			refusal, _ := errors.AsType[*hook.ProxyError](err)
			got := 0
			if refusal != nil && refusal.Param != "" {
				got = refusal.StatusCode
			}
			if got != c.want || got != 0 && e.sent() != 0 {
				t.Errorf("%s, open %v: %s: %v, want %d", c.who.APIKeyHash, c.open, fields, err, c.want)
			}
		}
	}
}

// A store the operator's fallback searches is not asked of the caller's key, one the client names there is.
func TestVectorStoresOfTheOperators(t *testing.T) {
	t.Parallel()
	const search = `"tools":[{"type":"file_search","vector_store_ids":["vs_company"]}]`
	for _, target := range []string{"gpt-az", "gpt"} {
		for fields, sent := range map[string]int{"": 2, "," + search: 0, `,"fallbacks":[{"model":"` + target + `",` + search + `}]`: 0} {
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			var err error
			tools := []any{map[string]any{"type": "file_search", "vector_store_ids": []any{"vs_company"}}}
			if settings.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"gpt": []any{map[string]any{"model": target, "tools": tools}}}}); err != nil {
				t.Fatal(err)
			}
			r, err := router.New(azureDeployments.All(), settings, noWait)
			if err != nil {
				t.Fatal(err)
			}
			e := &ownedEnv{newEnvOf(t, azureDeployments)}
			e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithVectorStores(responseid.VectorStores{}))
			e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"down"}}`), reply(200, "application/json", storedReply))
			_, err = e.as(hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}, `{"model":"gpt","input":"x"`+fields+`}`)
			refusal, _ := errors.AsType[*hook.ProxyError](err)
			if denied := refusal != nil && refusal.Type == "key_vector_store_access_denied"; denied != (sent == 0) || !denied && err != nil || e.sent() != sent {
				t.Errorf("to %s%s: sent %d times, want %d: %v", target, fields, e.sent(), sent, err)
			}
		}
	}
}

// Nor is one an auto router's tier searches, and what a fallback of the client's says beside it changes nothing.
func TestVectorStoresOfATier(t *testing.T) {
	t.Parallel()
	const search = `"tools":[{"type":"file_search","vector_store_ids":["vs_company"]}]`
	none := hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}
	tools := []any{map[string]any{"type": "file_search", "vector_store_ids": []any{"vs_company"}}}
	denied := func(err error) bool {
		refusal, _ := errors.AsType[*hook.ProxyError](err)
		return refusal != nil && refusal.Type == "key_vector_store_access_denied"
	}
	for _, provider := range []llm.Provider{llm.ProviderOpenAI, llm.ProviderAzure} {
		e := operatedEnv(t, tiered(provider, map[string]any{"tools": tools}), nil, nil, proxy.WithVectorStores(responseid.VectorStores{}))
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := e.as(none, `{"model":"smart","input":"hi"}`); err != nil {
			t.Errorf("%s: %v", provider, err)
		}
		if _, err := e.as(none, `{"model":"smart","input":"hi",`+search+`}`); !denied(err) || e.sent() != 1 {
			t.Errorf("%s: the client names the store: sent %d times, %v", provider, e.sent(), err)
		}
	}
	e := operatedEnv(t, azureDeployments, nil, []any{map[string]any{"gpt": []any{map[string]any{"model": "gpt-az", "tools": tools}}}},
		proxy.WithVectorStores(responseid.VectorStores{}))
	long := reply(400, "application/json", `{"error":{"message":"This model's maximum context length is 1 token","code":"context_length_exceeded"}}`)
	e.gw.reply = replies(long, reply(200, "application/json", storedReply))
	if _, err := e.as(none, `{"model":"gpt","input":"x","metadata":{"x":"vs_company"},"fallbacks":[{"model":"gpt","metadata":{"x":"vs_company"}}]}`); err != nil || e.sent() != 2 {
		t.Errorf("sent %d times, %v", e.sent(), err)
	}
}
