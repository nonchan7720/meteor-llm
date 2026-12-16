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
	e := newKeysEnv(t)
	code, gen := e.do(t, "sk-master", "POST", "/key/generate", `{"key_alias":"ci","user_id":"bob","team_id":"t1","duration":"30d","metadata":{"env":"prod"},"models":[],"key_type":"default"}`)
	key, _ := gen["key"].(string)
	if code != 200 || !strings.HasPrefix(key, "sk-") || gen["token_id"] != apikey.Hash(key) || gen["key_name"] != apikey.Abbreviate(key) ||
		gen["key_alias"] != "ci" || gen["user_id"] != "bob" || gen["team_id"] != "t1" || gen["expires"] == nil ||
		gen["created_by"] != auth.ProxyAdminName || gen["blocked"] != false || gen["token"] != nil {
		t.Fatalf("generate %d %v", code, gen)
	}

	code, info := e.do(t, "sk-master", "GET", "/key/info?key="+key, "")
	inner, _ := info["info"].(map[string]any)
	if code != 200 || info["key"] != key || inner["token"] != apikey.Hash(key) || inner["key_alias"] != "ci" || inner["metadata"].(map[string]any)["env"] != "prod" {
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

func TestKeyRoutesNeedTheMasterKey(t *testing.T) {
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

func TestKeyRequestErrors(t *testing.T) {
	e := newKeysEnv(t)
	for _, tt := range []struct {
		method, target, body, want string
		code                       int
	}{
		{"POST", "/key/generate", `{"models":["gpt"],"max_budget":10}`, "max_budget, models", 400},
		{"POST", "/key/generate", `{"key_alias":5}`, "key_alias", 400},
		{"POST", "/key/generate", `not json`, "JSON", 400},
		{"POST", "/key/update", `{"key":"sk-user-key-0001","tpm_limit":5}`, "tpm_limit", 400},
		{"POST", "/key/delete", `{}`, "At least one of 'keys' or 'key_aliases' must be provided.", 400},
		{"GET", "/key/info", ``, "key", 400},
		{"GET", "/key/list?page=x", ``, "page", 400},
		{"POST", "/key/block", `{"key":"sk-none-0000000001"}`, "Key not found.", 404},
	} {
		code, out := e.do(t, "sk-master", tt.method, tt.target, tt.body)
		if code != tt.code || !strings.Contains(errorMessage(out), tt.want) {
			t.Errorf("%s %s %s: %d %q", tt.method, tt.target, tt.body, code, errorMessage(out))
		}
	}
}

func TestKeyRoutesWithoutDatabase(t *testing.T) {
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
