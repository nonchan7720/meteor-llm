package proxy_test

import (
	"errors"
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
				_, err := e.asks(t, c.ct, who, c.body)
				refusal, _ := errors.AsType[*hook.ProxyError](err)
				denied := refusal != nil && refusal.StatusCode == 401 && refusal.Type == "key_vector_store_access_denied"
				if want := who.APIKeyHash == "other" || who.APIKeyHash == "none" && !open; denied != want || denied && e.sent() != before {
					t.Errorf("open %v: %s: %s: err = %v", open, who.APIKeyHash, c.body, err)
				}
			}
		}
	}
}
