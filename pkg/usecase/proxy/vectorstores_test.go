package proxy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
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
