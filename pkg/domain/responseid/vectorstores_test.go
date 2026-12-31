package responseid_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

// refusal is the error a client gets, with $ for the message's end when the key has no list.
func refusal(err error) string {
	e, ok := errors.AsType[*hook.ProxyError](err)
	if !ok {
		return ""
	}
	return strings.Join([]string{e.Message, e.Type, e.Param}, "|")
}

func TestVectorStores(t *testing.T) {
	t.Parallel()
	const (
		malformed = "vector_store_ids must be a list of strings|invalid_request_error|vector_store_ids"
		denied    = "|key_vector_store_access_denied|vector_store"
	)
	none := hook.UserAPIKeyAuth{APIKeyHash: "none", VirtualKey: true}
	empty := hook.UserAPIKeyAuth{APIKeyHash: "empty", VirtualKey: true, VectorStores: []string{}}
	ok := hook.UserAPIKeyAuth{APIKeyHash: "ok", VirtualKey: true, VectorStores: []string{"vs_ok", "vs_2"}}
	admin := hook.UserAPIKeyAuth{APIKeyHash: "admin", UserRole: hook.RoleProxyAdmin}
	anyone := hook.UserAPIKeyAuth{APIKeyHash: "x"}
	unlisted := func(id string) string {
		return "Key not allowed to access vector store. Tried to access " + id +
			". vector_store_deny_by_default is enabled and the key has no vector store grants" + denied
	}
	notOn := func(id string) string {
		return "User not allowed to access vector store. Tried to access " + id + ". Only allowed to access ['vs_ok', 'vs_2']" + denied
	}
	type want struct{ none, ok, admin, openNone, openOK string }
	all := func(id string) want { return want{none: unlisted(id), ok: notOn(id), openOK: notOn(id)} }
	bad := want{none: malformed, ok: malformed, admin: malformed}
	for body, want := range map[string]want{
		`{"tools":[{"type":"file_search","vector_store_ids":["vs_ok"]}]}`:                       {none: unlisted("vs_ok")},
		`{"tools":[{"type":"file_search","vector_store_ids":["vs_ok","vs_bad"]}]}`:              {none: unlisted("vs_ok"), ok: notOn("vs_bad"), openOK: notOn("vs_bad")},
		`{"tools":[{"type":"function","name":"f","vector_store_ids":["vs_bad"]}]}`:              all("vs_bad"),
		`{"tools":[{"type":"file_search","file_search":{"vector_store_ids":["vs_bad"]}}]}`:      all("vs_bad"),
		`{"tools":[{"type":"namespace","tools":[{"vector_store_ids":["vs_bad"]}]}]}`:            all("vs_bad"),
		`{"vector_store_ids":["vs_1"],"tools":[{"vector_store_ids":["vs_b"]}]}`:                 all("vs_1"),
		`{"input":[{"type":"additional_tools","tools":[{"vector_store_ids":["vs_bad"]}]}]}`:     all("vs_bad"),
		`{"retrieval_config":{"vector_store_id":"vs_bad"}}`:                                     all("vs_bad"),
		`{"extra_body":{"tools":[{"type":"file_search","vector_store_ids":["vs_bad"]}]}}`:       all("vs_bad"),
		`{"extra_body":{"vector_store_ids":["vs_bad"]}}`:                                        all("vs_bad"),
		`{"tool_resources":{"file_search":{"vector_store_ids":["vs_bad"]}}}`:                    all("vs_bad"),
		`{"tool_choice":{"type":"allowed_tools","tools":[{"vector_store_ids":["vs_bad"]}]}}`:    all("vs_bad"),
		`{"file_search":{"vector_store_ids":["vs_bad"]}}`:                                       all("vs_bad"),
		`{"vector_store_ids":[],"tools":[{"vector_store_ids":null},7,{"vector_store_ids":[]}]}`: {},
		// a type hides nothing but the field of its own
		`{"type":"tool_use","input":[{"type":"additional","tools":[{"vector_store_ids":["vs_bad"]}]}]}`:                              all("vs_bad"),
		`{"type":"code_execution_output","tools":[{"type":"x_tool_use","input":{"vector_store_ids":["vs_bad"]}}]}`:                   all("vs_bad"),
		`{"tools":[{"type":"code_execution_output","variables":{"vector_store_ids":["vs_bad"]},"function":{"type":"file_search"}}]}`: all("vs_bad"),
		`{"prompt":{"id":"p","variables":{"vector_store_ids":"x","vector_store_id":"x"}}}`:                                           {},
		`{"tools":"vs_bad"}`: {},
		`{"response_format":{"type":"json_object","response_schema":{"properties":{"vector_store_ids":{"type":"array"},"vector_store_id":"x"}}},"client_metadata":{"vector_store_id":"x"}}`: {},
		`{"metadata":{"vector_store_ids":["vs_bad"]},"tools":[{"type":"function","parameters":{"properties":{"vector_store_ids":{"type":"array"}}}}]}`:                                      {},
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"f","input":{"vector_store_ids":["vs_bad"]}}]}]}`:                                                            {},
		// what is no list of strings: an error where it could hide a store, but one id, or none, where the keys are open
		`{"vector_store_ids":"vs_bad"}`:                     {none: malformed, ok: malformed, admin: malformed, openOK: notOn("vs_bad")},
		`{"vector_store_ids":["vs_ok",1]}`:                  {none: malformed, ok: malformed, admin: malformed, openOK: malformed},
		`{"tools":[{"vector_store_ids":"vs_ok"}]}`:          bad,
		`{"tools":[{"vector_store_ids":{"a":1}}]}`:          bad,
		`{"tools":[{"vector_store_ids":["vs_ok",null]}]}`:   bad,
		`{"extra_body":{"tools":[{"vector_store_ids":7}]}}`: bad,
	} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			open bool
			auth hook.UserAPIKeyAuth
			want string
		}{
			{"none", false, none, want.none}, {"empty", false, empty, want.none}, {"ok", false, ok, want.ok}, {"admin", false, admin, want.admin},
			{"anyone", false, anyone, ""},
			{"open none", true, none, want.openNone}, {"open empty", true, empty, want.openNone}, {"open ok", true, ok, want.openOK}, {"open admin", true, admin, ""},
		} {
			err := responseid.VectorStores{Open: c.open}.Authorize(fields, c.auth, false, false, nil)
			if got := refusal(err); got != c.want || (err != nil) != (c.want != "") {
				t.Errorf("%s: %s: %v, want %q", c.name, body, err, c.want)
			}
		}
	}
	// a parameter its provider does not take is left out where the keys are open, with what no list of strings hides
	mixed := map[string]any{"vector_store_ids": []any{"vs_ok", 1}}
	for open, want := range map[bool]string{true: "", false: malformed} {
		if err := (responseid.VectorStores{Open: open}).Authorize(mixed, ok, true, false, nil); refusal(err) != want {
			t.Errorf("open %v, dropping parameters: %v", open, err)
		}
	}
}

// As TestObjectsBesideOwnData: nothing beside a store, or the store's place, hides it but the data of a model's or a
// client's it is part of.
func TestVectorStoresBesideOwnData(t *testing.T) {
	t.Parallel()
	key := hook.UserAPIKeyAuth{APIKeyHash: "k", VirtualKey: true}
	for _, place := range []string{
		`{%s}`,
		`{"tools":[{%s}]}`,
		`{"tools":[{"type":"function","function":{%s}}]}`,
		`{"tools":[{"type":"namespace","tools":[{%s}]}]}`,
		`{"input":[{"type":"additional_tools","tools":[{%s}]}]}`,
		`{"input":[{"role":"user","content":[{%s}]}]}`,
		`{"messages":[{"role":"user","content":[{%s}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{%s}]}]}]}`,
		`{"tool_choice":{%s}}`,
		`{"tool_resources":{"file_search":{%s}}}`,
		`{"retrieval_config":{%s}}`,
		`{"prompt":{"id":"p","variables":{"doc":{%s}}}}`,
		`{"extra_body":{%s}}`,
		`{"extra_body":{"tools":[{%s}]}}`,
		`{"extra_body":{"fallbacks":[{%s}]}}`,
	} {
		for _, b := range besideOwnData() {
			for _, store := range []string{`"vector_store_ids":["vs_bad"]`, `"vector_store_id":"vs_bad"`} {
				body := fmt.Sprintf(place, b+store)
				if err := (responseid.VectorStores{}).Authorize(fields(t, body), key, false, false, nil); !strings.Contains(refusal(err), "Tried to access vs_bad") {
					t.Errorf("%s: %v", body, err)
				}
			}
		}
	}
}
