package azureresponses_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azureresponses"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRequest(t *testing.T) {
	for _, c := range []struct {
		name string
		drop bool
		in   string
		want string
	}{
		{"passes the rest", false,
			`{"model":"dep","input":"hi","temperature":0.2,"text":{"verbosity":"low"}}`,
			`{"model":"dep","input":"hi","temperature":0.2,"text":{"verbosity":"low"}}`},
		{"input statuses", false,
			`{"input":[{"type":"message","role":"assistant","status":"completed","content":[]},{"type":"reasoning","status":"completed","summary":[],"content":null},{"type":"function_call","status":"completed","call_id":"c"},{"role":"user","content":"x","status":"s"}]}`,
			`{"input":[{"type":"message","role":"assistant","content":[]},{"type":"reasoning","summary":[],"content":null},{"type":"function_call","status":"completed","call_id":"c"},{"role":"user","content":"x","status":"s"}]}`},
		{"reasoning content under drop_params", true,
			`{"input":[{"type":"reasoning","status":"completed","summary":[],"content":[{"type":"reasoning_text","text":"t"}]}]}`,
			`{"input":[{"type":"reasoning","summary":[]}]}`},
		{"chat-shaped tools", false,
			`{"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}},{"type":"web_search"}]}`,
			`{"tools":[{"type":"function","name":"f","parameters":{"type":"object"}},{"type":"web_search"}]}`},
		{"context_management sent under drop_params", true,
			`{"input":"hi","context_management":[{"type":"compaction"}]}`,
			`{"input":"hi","context_management":[{"type":"compaction"}]}`},
		{"null context_management", false,
			`{"input":"hi","context_management":null}`,
			`{"input":"hi","context_management":null}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := decode(t, c.in)
			before := decode(t, c.in)
			got, err := azureresponses.Request(in, "dep", c.drop)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, decode(t, c.want)) {
				b, _ := json.Marshal(got)
				t.Errorf("got %s\nwant %s", b, c.want)
			}
			if !reflect.DeepEqual(in, before) {
				t.Error("the request was changed")
			}
		})
	}
}

func TestRequestRefusesContextManagement(t *testing.T) {
	_, err := azureresponses.Request(decode(t, `{"input":"hi","context_management":[{"type":"compaction"}]}`), "dep", false)
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok || he.StatusCode != http.StatusBadRequest || he.Class != "UnsupportedParamsError" {
		t.Fatalf("error %v", err)
	}
}
