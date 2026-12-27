package callback_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
)

// TestBuiltInTools compares the built-in tools logged of a request with LiteLLM's (testdata/gen/built_in_tools.py).
func TestBuiltInTools(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/built_in_tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Body   map[string]any
		Params json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tt := range cases {
		got, err := json.Marshal(callback.BuiltInTools(tt.Body).Logged())
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(t, got, tt.Params) {
			body, _ := json.Marshal(tt.Body)
			t.Errorf("%s:\n got %s\nwant %s", body, got, tt.Params)
		}
	}
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	canonical := func(raw []byte) string {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(v)
		return string(out)
	}
	return canonical(a) == canonical(b)
}

// A credential in a tool is not logged, where LiteLLM logs it, and what a guardrail masks in one later is.
func TestBuiltInToolsLogged(t *testing.T) {
	t.Parallel()
	location := map[string]any{"city": "Tokyo"}
	tool := map[string]any{"type": "web_search", "user_location": location, "api_key": "sk-1", "headers": map[string]any{"Cookie": "c-1"}}
	files := map[string]any{"type": "file_search", "authorization": "Bearer b-1"}
	params := callback.BuiltInTools(map[string]any{"tools": []any{tool, files}})
	location["city"] = "[CITY]"
	logged := params.Logged()
	location["city"] = "later"
	got, err := json.Marshal(logged)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-1", "c-1", "b-1", "Tokyo", "later"} {
		if strings.Contains(string(got), secret) {
			t.Errorf("%s is logged: %s", secret, got)
		}
	}
	if !strings.Contains(string(got), "[CITY]") || tool["api_key"] != "sk-1" {
		t.Errorf("logged %s of %v", got, tool)
	}
}
