package proxy_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// With file_deny_by_default a key names only the files it lists and those its calls made; a key that lists any is held
// to its list without it. All of it holds without the security of the ids, but for what a call made.
func TestFilesOfAKey(t *testing.T) {
	t.Parallel()
	alice := hook.UserAPIKeyAuth{APIKeyHash: "alice", VirtualKey: true}
	bob := hook.UserAPIKeyAuth{APIKeyHash: "bob", VirtualKey: true}
	lists := hook.UserAPIKeyAuth{APIKeyHash: "lists", VirtualKey: true, Files: []string{"file_1", "file_made"}}
	const (
		inInput  = `"input":[{"role":"user","content":[{"type":"input_file","file_id":"ID"}]}]`
		inSource = `"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"ID"}}]}]`
	)
	requests := []struct {
		ct   hook.CallType
		body string
	}{
		{hook.CallTypeResponses, `{"model":"gpt",` + inInput + `}`},
		{hook.CallTypeResponses, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":["ID"]}}]}`},
		{hook.CallTypeResponses, `{"model":"gpt","input":"x","extra_body":{` + inInput + `}}`},
		{hook.CallTypeResponses, `{"model":"gpt","input":"x","fallbacks":[{"model":"gpt",` + inInput + `}]}`},
		// named as a URL, which the translation makes an id of
		{hook.CallTypeResponses, `{"model":"claude","input":[{"role":"user","content":[{"type":"input_file","file_url":"ID"}]}]}`},
		{hook.CallTypeCompletion, `{"model":"gpt","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"ID"}}]}]}`},
		{hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":9,` + inSource + `}`},
		{hook.CallTypeAnthropicCountTokens, `{"model":"claude",` + inSource + `}`},
	}
	for _, c := range []struct {
		name           string
		deny, disabled bool
		// may are the files each caller may name of file_1 (listed), file_2 (no one knows) and file_made (alice's)
		may map[string]map[string]bool
	}{
		{"deny", true, false, map[string]map[string]bool{"alice": {"file_made": true}, "bob": {}, "lists": {"file_1": true, "file_made": true}}},
		{"deny, no security", true, true, map[string]map[string]bool{"alice": {}, "bob": {}, "lists": {"file_1": true, "file_made": true}}},
		{"open", false, false, map[string]map[string]bool{"alice": {"file_1": true, "file_2": true, "file_made": true}, "bob": {"file_1": true, "file_2": true},
			"lists": {"file_1": true, "file_made": true}}},
	} {
		security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, DenyFiles: c.deny, Disabled: c.disabled})
		e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
		if err := security.RecordItems(t.Context(), nil, []string{"file_made"}, alice); err != nil {
			t.Fatal(err)
		}
		for _, r := range requests {
			for _, id := range []string{"file_1", "file_2", "file_made", "https://example.com/a.pdf", "HTTPS://example.com/a.pdf", "data:application/pdf;base64,JVBERi0="} {
				for _, who := range []hook.UserAPIKeyAuth{alice, bob, lists, adminKey} {
					want := who.APIKeyHash == "admin" || strings.Contains(id, ":") || c.may[who.APIKeyHash][id]
					before := e.sent()
					_, err := e.asks(t, r.ct, who, strings.ReplaceAll(r.body, "ID", id))
					refusal, _ := errors.AsType[*hook.ProxyError](err)
					notListed := refusal != nil && refusal.StatusCode == 401 && refusal.Type == "key_file_access_denied" && refusal.Param == "file"
					if denied := notListed || isForbidden(err); denied == want || denied && e.sent() != before {
						t.Errorf("%s: %s names %s in %s: %v, want it sent: %v", c.name, who.APIKeyHash, id, r.body, err, want)
					}
				}
			}
		}
	}
}

// What is sent is checked as the provider gets it: Azure's gets the fields of a tool's function in the tool. The
// arguments of a call sent to Converse are any names.
func TestFilesAsSent(t *testing.T) {
	t.Parallel()
	security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, DenyFiles: true})
	bob := hook.UserAPIKeyAuth{APIKeyHash: "bob", VirtualKey: true}
	for _, tool := range []string{
		`{"type":"x_code_execution_output","function":{"type":"code_interpreter","container":{"type":"auto","file_ids":["file_1"]}}}`,
		`{"type":"tool_use","function":{"type":"image_generation","input_image_mask":{"file_id":"file_1"}}}`,
		// seen only once the type is raised
		`{"type":"code_execution_output","file_id":"file_1","function":{"type":"x"}}`,
	} {
		e := newEnvOf(t, azureDeployments)
		e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithResponseIDSecurity(security))
		_, err := (&ownedEnv{e}).as(bob, `{"type":"code_execution_output","model":"gpt-az","input":"x","tools":[`+tool+`]}`)
		if refusal, _ := errors.AsType[*hook.ProxyError](err); refusal == nil || refusal.Type != "key_file_access_denied" || (&ownedEnv{e}).sent() != 0 {
			t.Errorf("%s: %v", tool, err)
		}
	}
	e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
	e.gw.reply = reply(200, "application/json", `{"output":{"message":{"role":"assistant","content":[{"text":"a"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`)
	inline := `{"model":"bedrock-nova","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"data:application/pdf;base64,JVBERi0="}}]}]}`
	if _, err := e.asks(t, hook.CallTypeCompletion, bob, inline); err != nil {
		t.Error(err)
	} else if _, sent := e.gw.last(t); !strings.Contains(fmt.Sprint(sent), "JVBERi0=") {
		t.Errorf("sent %v", sent)
	}
	body := `{"model":"bedrock-nova","max_tokens":9,"tools":[{"name":"f","input_schema":{"type":"object","properties":{}}}],"messages":[{"role":"user","content":"x"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{"file_id":"x"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}]}`
	if _, err := e.asks(t, hook.CallTypeAnthropicMessages, bob, body); err != nil {
		t.Error(err)
	}
}

// A cached answer is given out where no record tells whose its files are: the key cannot name them.
func TestCachedFilesWithoutSecurity(t *testing.T) {
	t.Parallel()
	cache := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
	settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes, MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}
	e := newOwnedEnv(t, nil, proxy.WithResponseCache(settings, cache, 0), proxy.WithResponseIDSecurity(responseid.New(
		responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, DenyFiles: true, Disabled: true})))
	e.gw.reply = reply(200, "application/json", executed)
	key := hook.UserAPIKeyAuth{APIKeyHash: "k", VirtualKey: true}
	for range 2 {
		w, err := e.asks(t, hook.CallTypeAnthropicMessages, key, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"x"}]}`)
		if err != nil || !strings.Contains(w.Body.String(), "file_made") {
			t.Fatalf("%v: %s", err, w.Body)
		}
		for range 200 {
			cache.mu.Lock()
			stored := len(cache.m)
			cache.mu.Unlock()
			if stored > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if e.sent() != 1 {
		t.Errorf("sent %d times: the cached answer is not given", e.sent())
	}
}

// A file an auto router's tier or a fallback of the operator's names is not asked of the caller's key, one the client
// names there is, whatever else the client says.
func TestFilesOfTheOperators(t *testing.T) {
	t.Parallel()
	const named = `"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":["file_company"]}}]`
	tools := map[string]any{"tools": codeIn(map[string]any{"type": "auto", "file_ids": []any{"file_company"}})}
	security := proxy.WithResponseIDSecurity(responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, DenyFiles: true}))
	bob := hook.UserAPIKeyAuth{APIKeyHash: "bob", VirtualKey: true}
	denied := func(err error) bool {
		refusal, _ := errors.AsType[*hook.ProxyError](err)
		return refusal != nil && refusal.Type == "key_file_access_denied"
	}
	for _, provider := range []llm.Provider{llm.ProviderOpenAI, llm.ProviderAzure} {
		e := operatedEnv(t, tiered(provider, tools), nil, nil, security)
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := e.as(bob, `{"model":"smart","input":"hi"}`); err != nil {
			t.Errorf("%s: %v", provider, err)
		}
		if _, err := e.as(bob, `{"model":"smart","input":"hi",`+named+`}`); !denied(err) || e.sent() != 1 {
			t.Errorf("%s: the client names the file: sent %d times, %v", provider, e.sent(), err)
		}
	}
	for _, target := range []string{"gpt-az", "gpt"} {
		for fields, sent := range map[string]int{"": 2, `,"metadata":{"x":"file_company"}`: 2, "," + named: 0, `,"fallbacks":[{"model":"gpt",` + named + `}]`: 0} {
			e := operatedEnv(t, azureDeployments, []any{map[string]any{"gpt": []any{map[string]any{"model": target, "tools": tools["tools"]}}}}, nil, security)
			e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"down"}}`), reply(200, "application/json", storedReply))
			if _, err := e.as(bob, `{"model":"gpt","input":"x"`+fields+`}`); denied(err) != (sent == 0) || !denied(err) && err != nil || e.sent() != sent {
				t.Errorf("to %s%s: sent %d times, want %d: %v", target, fields, e.sent(), sent, err)
			}
		}
	}
}
