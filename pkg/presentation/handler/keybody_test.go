package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func detailJSON(t *testing.T, err error) string {
	t.Helper()
	v, ok := errors.AsType[*validationError](err)
	if !ok {
		t.Fatalf("not a validation error: %v", err)
	}
	b, _ := json.Marshal(v.body())
	return string(b)
}

func TestReadKeyBodyJSON(t *testing.T) {
	t.Parallel()
	// FastAPI's answers to a body that is not JSON, at Python's character positions
	for body, want := range map[string]string{
		`{"key_alias":"x"} trailing`: `{"detail":[{"loc":["body",18],"msg":"JSON decode error","type":"json_invalid"}]}`,
		`{"key_alias":`:              `{"detail":[{"loc":["body",13],"msg":"JSON decode error","type":"json_invalid"}]}`,
		`{"key_alias":x}`:            `{"detail":[{"loc":["body",13],"msg":"JSON decode error","type":"json_invalid"}]}`,
		`{"é":x}`:                    `{"detail":[{"loc":["body",5],"msg":"JSON decode error","type":"json_invalid"}]}`,
		``:                           `{"detail":[{"loc":["body"],"msg":"Field required","type":"missing"}]}`,
		`not json`:                   `{"detail":[{"loc":["body",0],"msg":"JSON decode error","type":"json_invalid"}]}`,
		`{"a":tru}`:                  `{"detail":[{"loc":["body",5],"msg":"JSON decode error","type":"json_invalid"}]}`,
		`{"a":-}`:                    `{"detail":[{"loc":["body",5],"msg":"JSON decode error","type":"json_invalid"}]}`,
	} {
		r := httptest.NewRequest(http.MethodPost, "/key/generate", strings.NewReader(body))
		_, err := readKeyBody(httptest.NewRecorder(), r, generateFields)
		if got := detailJSON(t, err); got != want {
			t.Errorf("%q:\n got  %s\n want %s", body, got, want)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/key/generate", strings.NewReader(`[]`))
	_, err := readKeyBody(httptest.NewRecorder(), r, generateFields)
	if e, ok := errors.AsType[*hook.ProxyError](err); !ok || *e != (hook.ProxyError{StatusCode: 400,
		Message: "Invalid JSON payload: expected an object", Type: "invalid_request_error", Param: "request_body"}) {
		t.Errorf("[]: %v", err)
	}
}

func TestReadKeyBodyTypes(t *testing.T) {
	t.Parallel()
	// pydantic's errors for fields of the wrong type; lax booleans pass
	for body, want := range map[string]string{
		`{"key_alias":5}`:  `{"detail":[{"loc":["body","key_alias"],"msg":"Input should be a valid string","type":"string_type"}]}`,
		`{"metadata":"x"}`: `{"detail":[{"loc":["body","metadata"],"msg":"Input should be a valid dictionary","type":"dict_type"}]}`,
		`{"blocked":"maybe"}`: `{"detail":[{"loc":["body","blocked"],"msg":"Input should be a valid boolean, unable to interpret input",` +
			`"type":"bool_parsing"}]}`,
		`{"blocked":2}`:  `{"detail":[{"loc":["body","blocked"],"msg":"Input should be a valid boolean, unable to interpret input","type":"bool_parsing"}]}`,
		`{"blocked":[]}`: `{"detail":[{"loc":["body","blocked"],"msg":"Input should be a valid boolean","type":"bool_type"}]}`,
		`{"key":5,"metadata":[]}`: `{"detail":[{"loc":["body","key"],"msg":"Input should be a valid string","type":"string_type"},` +
			`{"loc":["body","metadata"],"msg":"Input should be a valid dictionary","type":"dict_type"}]}`,
	} {
		r := httptest.NewRequest(http.MethodPost, "/key/generate", strings.NewReader(body))
		_, err := readKeyBody(httptest.NewRecorder(), r, generateFields)
		if got := detailJSON(t, err); got != want {
			t.Errorf("%s:\n got  %s\n want %s", body, got, want)
		}
	}
	for body, want := range map[string]bool{`{"blocked":"yes"}`: true, `{"blocked":"Off"}`: false, `{"blocked":1}`: true, `{"blocked":true}`: true} {
		r := httptest.NewRequest(http.MethodPost, "/key/generate", strings.NewReader(body))
		b, err := readKeyBody(httptest.NewRecorder(), r, generateFields)
		if err != nil || b.boolean("blocked") == nil || *b.boolean("blocked") != want {
			t.Errorf("%s: %v %v", body, b.boolean("blocked"), err)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/key/delete", strings.NewReader(`{"keys":["a",1],"key_aliases":"b"}`))
	_, err := readKeyBody(httptest.NewRecorder(), r, deleteFields)
	want := `{"detail":[{"loc":["body","keys",1],"msg":"Input should be a valid string","type":"string_type"},` +
		`{"loc":["body","key_aliases"],"msg":"Input should be a valid list","type":"list_type"}]}`
	if got := detailJSON(t, err); got != want {
		t.Errorf("delete:\n got  %s\n want %s", got, want)
	}
}

func TestQueryParams(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]string{
		"size=0":   `{"detail":[{"loc":["query","size"],"msg":"Input should be greater than or equal to 1","type":"greater_than_equal"}]}`,
		"size=101": `{"detail":[{"loc":["query","size"],"msg":"Input should be less than or equal to 100","type":"less_than_equal"}]}`,
		"page=0":   `{"detail":[{"loc":["query","page"],"msg":"Input should be greater than or equal to 1","type":"greater_than_equal"}]}`,
		"page=x&return_full_object=maybe": `{"detail":[{"loc":["query","page"],"msg":"Input should be a valid integer, unable to parse string as an integer","type":"int_parsing"},` +
			`{"loc":["query","return_full_object"],"msg":"Input should be a valid boolean, unable to interpret input","type":"bool_parsing"}]}`,
	} {
		r := httptest.NewRequest(http.MethodGet, "/key/list?"+query, nil)
		_, err := readListQuery(r)
		if got := detailJSON(t, err); got != want {
			t.Errorf("%s:\n got  %s\n want %s", query, got, want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/key/list?page=2&size=5&return_full_object=True&substring_matching=1&key_alias=Al&status=active&organization_id=o", nil)
	q, err := readListQuery(r)
	if err != nil || q.in.Page != 2 || q.in.Size != 5 || !q.full || !q.in.Filter.Substring || q.in.Filter.KeyAlias != "Al" || q.in.Status != "active" || !q.in.Unmatched {
		t.Errorf("%+v %v", q, err)
	}
}
