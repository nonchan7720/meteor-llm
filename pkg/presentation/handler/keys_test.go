package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

type keysEnv struct {
	mux  *http.ServeMux
	repo *apikeytest.Memory
}

func newKeysEnv(t *testing.T) *keysEnv {
	t.Helper()
	repo := apikeytest.New(apikey.Key{Token: apikey.Hash("sk-user-key-0001"), UserID: "alice-user"})
	mux := http.NewServeMux()
	handler.NewKeys(auth.New([]string{"sk-master"}, repo), keyadmin.New(repo)).Register(mux)
	return &keysEnv{mux: mux, repo: repo}
}

func (e *keysEnv) do(t *testing.T, key, method, target, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %d %s", method, target, w.Code, w.Body.String())
	}
	return w.Code, out
}

func errorMessage(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

func TestKeyLifecycle(t *testing.T) {
	t.Parallel()
	e := newKeysEnv(t)
	code, gen := e.do(t, "sk-master", "POST", "/key/generate", `{"key_alias":"ci","user_id":"bob","team_id":"t1","duration":"30d","metadata":{"env":"prod"},"models":[],"key_type":"default"}`)
	key, _ := gen["key"].(string)
	if code != 200 || !strings.HasPrefix(key, "sk-") || gen["token_id"] != apikey.Hash(key) || gen["key_name"] != apikey.Abbreviate(key) ||
		gen["key_alias"] != "ci" || gen["user_id"] != "bob" || gen["team_id"] != "t1" || gen["expires"] == nil ||
		gen["created_by"] != auth.ProxyAdminName || gen["blocked"] != nil || gen["token"] != apikey.Hash(key) || gen["duration"] != nil ||
		!strings.HasSuffix(gen["created_at"].(string), "Z") {
		t.Fatalf("generate %d %v", code, gen)
	}

	code, info := e.do(t, "sk-master", "GET", "/key/info?key="+key, "")
	inner, _ := info["info"].(map[string]any)
	if code != 200 || info["key"] != key || inner["token"] != nil || inner["status"] != "active" || inner["key_alias"] != "ci" ||
		inner["metadata"].(map[string]any)["env"] != "prod" || !strings.HasSuffix(inner["created_at"].(string), "+00:00") {
		t.Errorf("info %d %v", code, info)
	}

	code, upd := e.do(t, "sk-master", "POST", "/key/update", `{"key":"`+key+`","key_alias":"ci-2","duration":null}`)
	if code != 200 || upd["key"] != key || upd["key_alias"] != "ci-2" || upd["expires"] != nil || upd["user_id"] != "bob" {
		t.Errorf("update %d %v", code, upd)
	}

	code, blk := e.do(t, "sk-master", "POST", "/key/block", `{"key":"`+key+`"}`)
	if code != 200 || blk["blocked"] != true {
		t.Errorf("block %d %v", code, blk)
	}
	if code, _ := e.do(t, key, "GET", "/key/info?key="+key, ""); code != 401 {
		t.Errorf("blocked key still authenticates: %d", code)
	}
	if code, unb := e.do(t, "sk-master", "POST", "/key/unblock", `{"key":"`+apikey.Hash(key)+`"}`); code != 200 || unb["blocked"] != false {
		t.Errorf("unblock %d %v", code, unb)
	}

	code, list := e.do(t, "sk-master", "GET", "/key/list?size=1", "")
	if keys, _ := list["keys"].([]any); code != 200 || len(keys) != 1 || list["total_count"] != 2.0 || list["current_page"] != 1.0 || list["total_pages"] != 2.0 {
		t.Errorf("list %d %v", code, list)
	}
	code, list = e.do(t, "sk-master", "GET", "/key/list?user_id=bob&return_full_object=true", "")
	if keys, _ := list["keys"].([]any); code != 200 || len(keys) != 1 || keys[0].(map[string]any)["key_alias"] != "ci-2" {
		t.Errorf("list full %d %v", code, list)
	}

	code, del := e.do(t, "sk-master", "POST", "/key/delete", `{"key_aliases":["ci-2"]}`)
	if deleted, _ := del["deleted_keys"].([]any); code != 200 || len(deleted) != 1 || deleted[0] != "ci-2" {
		t.Errorf("delete %d %v", code, del)
	}
	if code, _ := e.do(t, "sk-master", "GET", "/key/info?key="+key, ""); code != 404 {
		t.Errorf("deleted key: %d", code)
	}
}

// The object permission of a key: what LiteLLM 1.113.0 answers to the same requests, but for the files, which it has not.
func TestKeyObjectPermission(t *testing.T) {
	t.Parallel()
	e := newKeysEnv(t)
	shown := func(out map[string]any) string {
		b, _ := json.Marshal(out["object_permission"])
		return string(b)
	}
	for given, want := range map[string]string{
		`{"vector_stores":["vs_a","vs_b"]}`: `{"vector_stores":["vs_a","vs_b"]}`,
		`{"vector_stores":[]}`:              `{"vector_stores":[]}`,
		`{"vector_stores":null}`:            `{"vector_stores":[]}`,
		`{"mcp_servers":[]}`:                `{"vector_stores":[]}`,
		`null`:                              `null`,
		`{"files":["file-a"]}`:              `{"files":["file-a"],"vector_stores":[]}`,
	} {
		code, gen := e.do(t, "sk-master", "POST", "/key/generate", `{"object_permission":`+given+`}`)
		if code != 200 || shown(gen) != "null" {
			t.Errorf("generate %s: %d %v", given, code, gen)
		}
		_, info := e.do(t, "sk-master", "GET", "/key/info?key="+gen["key"].(string), "")
		if got := shown(info["info"].(map[string]any)); got != want {
			t.Errorf("info of %s = %s, want %s", given, got, want)
		}
	}

	_, gen := e.do(t, "sk-master", "POST", "/key/generate", `{"object_permission":{"vector_stores":["vs_a"]}}`)
	key := gen["key"].(string)
	for _, c := range []struct{ body, want string }{
		{`,"object_permission":{"vector_stores":["vs_c"]}`, `{"vector_stores":["vs_c"]}`},
		{`,"object_permission":{}`, `{"vector_stores":["vs_c"]}`},
		{`,"object_permission":null`, `{"vector_stores":["vs_c"]}`},
		{`,"key_alias":"zz"`, `{"vector_stores":["vs_c"]}`},
		{`,"object_permission":{"files":["file-a"]}`, `{"files":["file-a"],"vector_stores":["vs_c"]}`},
		{`,"object_permission":{"vector_stores":[]}`, `{"files":["file-a"],"vector_stores":[]}`},
		{`,"object_permission":{"files":[]}`, `{"files":[],"vector_stores":[]}`},
	} {
		if code, upd := e.do(t, "sk-master", "POST", "/key/update", `{"key":"`+key+`"`+c.body+`}`); code != 200 || shown(upd) != c.want {
			t.Errorf("update %s: %d %s, want %s", c.body, code, shown(upd), c.want)
		}
	}
	if code, blk := e.do(t, "sk-master", "POST", "/key/block", `{"key":"`+key+`"}`); code != 200 || shown(blk) != "null" {
		t.Errorf("block: %d %v", code, blk)
	}

	for body, want := range map[string]string{
		`{"object_permission":{"vector_stores":"vs_a"}}`:     `{"detail":[{"loc":["body","object_permission","vector_stores"],"msg":"Input should be a valid list","type":"list_type"}]}`,
		`{"object_permission":{"vector_stores":["a",1]}}`:    `{"detail":[{"loc":["body","object_permission","vector_stores",1],"msg":"Input should be a valid string","type":"string_type"}]}`,
		`{"object_permission":{"files":"file-a"}}`:           `{"detail":[{"loc":["body","object_permission","files"],"msg":"Input should be a valid list","type":"list_type"}]}`,
		`{"object_permission":["vs"]}`:                       `{"detail":[{"loc":["body","object_permission"],"msg":"Input should be a valid dictionary or object to extract fields from","type":"model_attributes_type"}]}`,
		`{"object_permission":{"mcp_servers":["x"]}}`:        "object_permission.mcp_servers",
		`{"object_permission":{"vector_store":["vs_typo"]}}`: "object_permission.vector_store",
	} {
		code, out := e.do(t, "sk-master", "POST", "/key/generate", body)
		b, _ := json.Marshal(out)
		if refused := strings.HasPrefix(want, "{"); refused && (code != 422 || string(b) != want) || !refused && (code != 400 || !strings.HasSuffix(errorMessage(out), ": "+want)) {
			t.Errorf("%s: %d %s, want %s", body, code, b, want)
		}
	}
	for _, list := range []string{"vector_stores", "files"} {
		if code, out := e.do(t, "sk-master", "POST", "/key/update", `{"key":"`+key+`","object_permission":{"`+list+`":null}}`); code != 400 {
			t.Errorf("a null list: %d %v", code, out)
		}
	}
}

func TestKeyRoutesNeedTheMasterKey(t *testing.T) {
	t.Parallel()
	e := newKeysEnv(t)
	code, out := e.do(t, "sk-user-key-0001", "POST", "/key/generate", `{}`)
	want := "Authentication Error, Only proxy admin can be used to generate, delete, update info for new keys/users/teams. Route=/key/generate. Your role=unknown. Your user_id=alice-**er"
	if code != 401 || errorMessage(out) != want {
		t.Errorf("%d %q", code, errorMessage(out))
	}
	if code, _ := e.do(t, "sk-wrong", "GET", "/key/list", ""); code != 401 {
		t.Errorf("wrong key: %d", code)
	}
}

func TestKeyRoutesForAVirtualKey(t *testing.T) {
	t.Parallel()
	e := newKeysEnv(t)
	own := apikey.Hash("sk-user-key-0001")
	// a key reads its own info, by default or by name
	for _, target := range []string{"/key/info", "/key/info?key=sk-user-key-0001", "/key/info?key=" + own} {
		code, out := e.do(t, "sk-user-key-0001", "GET", target, "")
		if code != 200 || out["info"].(map[string]any)["user_id"] != "alice-user" {
			t.Errorf("%s: %d %v", target, code, out)
		}
	}
	if code, out := e.do(t, "sk-user-key-0001", "GET", "/key/info", ""); out["key"] != own {
		t.Errorf("info key: %d %v", code, out)
	}
	code, out := e.do(t, "sk-user-key-0001", "GET", "/key/info?key=sk-other-key-0002", "")
	if code != 403 || errorMessage(out) != "You are not allowed to access this key's info. Your role=internal_user" {
		t.Errorf("other key's info: %d %v", code, out)
	}
	code, out = e.do(t, "sk-user-key-0001", "GET", "/key/list", "")
	if code != 403 || out["error"].(map[string]any)["param"] != "user_id" {
		t.Errorf("list: %d %v", code, out)
	}
	// the master key is not a stored key
	if code, out := e.do(t, "sk-master", "GET", "/key/info", ""); code != 404 || errorMessage(out) != "Key not found in database" {
		t.Errorf("master key info: %d %v", code, out)
	}
}

func TestKeyRequestErrors(t *testing.T) {
	t.Parallel()
	e := newKeysEnv(t)
	for _, tt := range []struct {
		method, target, body, want string
		code                       int
	}{
		{"POST", "/key/generate", `{"models":["gpt"],"max_budget":10}`, "max_budget, models", 400},
		{"POST", "/key/generate", `{"key_type":"management"}`, "key_type", 400},
		// 0 is a limit (no requests, no budget), not the absence of one: refused, never ignored
		{"POST", "/key/generate", `{"rpm_limit":0,"max_budget":0,"spend":0}`, "max_budget, rpm_limit", 400},
		{"POST", "/key/update", `{"key":"sk-user-key-0001","tpm_limit":0}`, "tpm_limit", 400},
		{"POST", "/key/generate", `{"key_alias":5}`, `"loc":["body","key_alias"]`, 422},
		{"POST", "/key/generate", `not json`, `"loc":["body",0],"msg":"JSON decode error"`, 422},
		{"POST", "/key/generate", `[]`, "Invalid JSON payload: expected an object", 400},
		{"POST", "/key/generate", `{"duration":"45"}`, "Unsupported duration unit, passed duration: 45", 500},
		{"POST", "/key/update", `{"key":"sk-user-key-0001","tpm_limit":5}`, "tpm_limit", 400},
		{"POST", "/key/update", `{"key":"sk-user-key-0001","duration":"45"}`, "Unsupported duration unit, passed duration: 45", 400},
		{"POST", "/key/update", `{"user_id":"x"}`, "Value error, either key or key_alias must be provided", 422},
		{"POST", "/key/update", `{"key_alias":"none"}`, "Key not found. No key with key_alias='none'.", 404},
		{"POST", "/key/delete", `{}`, "Value error, At least one of 'keys' or 'key_aliases' must be provided.", 422},
		{"POST", "/key/delete", `{"keys":["sk-none-0000000001"]}`, "{'error': 'No keys found'}", 404},
		{"GET", "/key/list?page=x", ``, `"loc":["query","page"]`, 422},
		{"GET", "/key/list?status=gone", ``, "Invalid status value", 400},
		{"POST", "/key/block", `{"key":"sk-none-0000000001"}`, "Key not found.", 404},
		{"POST", "/key/block", `{}`, `"loc":["body","key"],"msg":"Field required"`, 422},
		{"POST", "/key/block", `{"key":""}`, "Invalid key format.", 400},
	} {
		r := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
		r.Header.Set("Authorization", "Bearer sk-master")
		w := httptest.NewRecorder()
		e.mux.ServeHTTP(w, r)
		if w.Code != tt.code || !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s %s %s: %d %s", tt.method, tt.target, tt.body, w.Code, w.Body.String())
		}
	}
}

func TestKeyRoutesWithoutDatabase(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	handler.NewKeys(auth.New([]string{"sk-master"}, nil), nil).Register(mux)
	r := httptest.NewRequest("GET", "/key/list", nil)
	r.Header.Set("Authorization", "Bearer sk-master")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "database_url") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
