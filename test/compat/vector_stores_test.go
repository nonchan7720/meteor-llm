//go:build compat

package compat_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
)

// grantedKey makes key with the object permission.
func grantedKey(key, permission string) keyStep {
	s := generate(fmt.Sprintf(`{"key":%q,"key_alias":%q,"object_permission":%s}`, key, key[3:], permission))
	s.allow = []string{"$.body*"} // TestKeys' to compare, as keyOf's
	return s
}

const (
	keyNoStores    = "sk-compat-stores-none1"
	keyStores      = "sk-compat-stores-list1"
	keyEmptyStores = "sk-compat-stores-none2"
)

// TestVectorStores: which vector stores a key may name, where LiteLLM reads them. The setting is written out: left
// out, meteor-llm denies, as its owner decided, and LiteLLM does not.
func TestVectorStores(t *testing.T) {
	inLane(t, &keysLane)
	keys := []keyStep{grantedKey(keyNoStores, `null`), grantedKey(keyStores, `{"vector_stores":["vs_ok","vs_2"]}`), grantedKey(keyEmptyStores, `{"vector_stores":[]}`)}
	responses := func(fields string) [2]string {
		return [2]string{"/v1/responses", fmt.Sprintf(`{"model":%q,"input":"Say hello"%s}`, ownedGroup, fields)}
	}
	search := func(ids string) string { return `,"tools":[{"type":"file_search","vector_store_ids":` + ids + `}]` }
	names := map[string][2]string{
		"listed":           responses(search(`["vs_ok"]`)),
		"listed and not":   responses(search(`["vs_ok","vs_bad"]`)),
		"none":             responses(search(`[]`)),
		"additional tools": {"/v1/responses", fmt.Sprintf(`{"model":%q,"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]},{"role":"user","content":"Say hello"}]}`, ownedGroup)},
		"unknown model":    {"/v1/responses", `{"model":"no-such-model","input":"x","tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]}`},
		"chat":             {"/v1/chat/completions", `{"model":"gpt-native","messages":[{"role":"user","content":"Say hello"}],"tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]}`},
		"messages":         {"/v1/messages", `{"model":"claude-native","max_tokens":64,"messages":[{"role":"user","content":"Say hello"}],"tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]}`},
		"count tokens":     {"/v1/messages/count_tokens", `{"model":"claude-native","messages":[{"role":"user","content":"Say hello"}],"tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]}`},
	}
	malformed := map[string][2]string{
		"a string":    responses(search(`"vs_ok"`)),
		"mixed":       responses(search(`["vs_ok",1]`)),
		"at the top":  responses(`,"vector_store_ids":["vs_ok",1]`),
		"no strings":  responses(`,"vector_store_ids":{"a":1}`),
		"in no tool":  responses(`,"vector_store_ids":"vs_ok"`),
		"in the chat": {"/v1/chat/completions", `{"model":"gpt-native","messages":[{"role":"user","content":"Say hello"}],"tools":[{"type":"file_search","vector_store_ids":"vs_ok"}]}`},
	}
	// refused is whether the key may not name the stores of a request of names, open the setting's value
	refused := func(open bool, key, name string) bool {
		switch key {
		case masterKey:
			return false
		case keyStores:
			return name != "none" && name != "listed"
		}
		return !open && name != "none"
	}
	asks := func(key, name string, req [2]string, refused bool) keyStep {
		s := asKey(key+" names "+name, http.MethodPost, key, req[0], req[1])
		switch req[0] {
		case "/v1/messages":
			s.replies = []reply{jsonReply(anthropicText)}
		case "/v1/messages/count_tokens":
			s.replies, s.logs = []reply{jsonReply(`{"input_tokens":7}`)}, 0
			if !refused { // as TestNative/messages/count-tokens (known_test.go)
				s.allow = []string{"$.body.litellm_count_source", "$.upstream[*].header.anthropic-beta"}
			}
		case "/v1/chat/completions":
			s.replies = []reply{jsonReply(openAIChatText)}
		default:
			s.replies = []reply{jsonReply(openAIText)}
		}
		if refused {
			s.allow = refusedLog
		} else if name == "unknown model" { // as TestProxyEdges/unknown-model (known_test.go)
			s.allow = []string{"$.body.error.provider_specific_fields*"}
		}
		return s
	}
	of := func(open bool, key string, requests map[string][2]string) (steps []keyStep) {
		for _, name := range slices.Sorted(maps.Keys(requests)) {
			_, bad := malformed[name]
			steps = append(steps, asks(key, name, requests[name], bad || refused(open, key, name)))
		}
		return steps
	}
	t.Run("denied", func(t *testing.T) {
		l, m := settingsPair(t, "stores", "  vector_store_deny_by_default: true\n")
		var scenarios []keyScenario
		for _, key := range []string{keyNoStores, keyStores, keyEmptyStores, masterKey} {
			scenarios = append(scenarios, scenario(key, keys, of(false, key, names), of(false, key, malformed)))
		}
		runKeyScenariosOn(t, l, m, scenarios)
	})
	t.Run("open", func(t *testing.T) {
		l, m := settingsPair(t, "stores-open", "  vector_store_deny_by_default: false\n")
		var scenarios []keyScenario
		for _, key := range []string{keyNoStores, keyStores, keyEmptyStores} {
			scenarios = append(scenarios, scenario(key, keys, of(true, key, names)))
		}
		scenarios = append(scenarios, scenario("malformed", keys, []keyStep{asks(keyStores, "at the top", malformed["at the top"], true),
			asks(keyStores, "in no tool", responses(`,"vector_store_ids":"vs_bad"`), true)}))
		runKeyScenariosOn(t, l, m, scenarios)
	})
}

// TestVectorStoresElsewhere: a store a request names where LiteLLM does not look, but a provider, or a fallback, reads
// it. LiteLLM passes it on; meteor-llm refuses it as anywhere else, as its owner decided, and does so when the setting
// is left out.
func TestVectorStoresElsewhere(t *testing.T) {
	inLane(t, &keysLane)
	const search = `"tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]`
	for _, p := range []*proxy{litellmDB, meteorDB} {
		for _, key := range []string{keyNoStores, keyStores} {
			permission := `null`
			if key == keyStores {
				permission = `{"vector_stores":["vs_ok"]}`
			}
			if resp, err := p.do(t.Context(), grantedKey(key, permission).req); err != nil || resp.Status != http.StatusOK {
				t.Fatalf("%s: key: %v %d %s", p.name, err, resp.Status, resp.Body)
			}
			for _, fields := range []string{
				`,"extra_body":{` + search + `}`,
				`,"extra_body":{"vector_store_ids":["vs_bad"]}`,
				fmt.Sprintf(`,"fallbacks":[{"model":%q,%s}]`, ownedGroup, search),
				fmt.Sprintf(`,"fallbacks":[{"model":%q,"extra_body":{%s}}]`, ownedGroup, search),
			} {
				p.upstream.script(jsonReply(openAIText))
				resp, err := p.do(t.Context(), creates("", key, ownedGroup, fields).req)
				if err != nil {
					t.Fatalf("%s: %v", p.name, err)
				}
				want, sent := http.StatusOK, 1
				if p == meteorDB {
					want, sent = http.StatusUnauthorized, 0
				}
				if n := len(p.upstream.requests()); resp.Status != want || n != sent {
					t.Errorf("%s: %s sends %s: %d after %d calls, want %d: %s", p.name, key, fields, resp.Status, n, want, resp.Body)
				}
			}
		}
	}
}
