package safejson_test

import (
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/safejson"
)

// nested is depth levels of {"a": ...} around leaf.
func nested(depth int, leaf any) any {
	v := leaf
	for range depth {
		v = map[string]any{"a": v}
	}
	return v
}

func TestDumpCapsDepth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"shallow", map[string]any{"a": []any{1, "x", nil}}, `{"a":[1,"x",null]}`},
		{"at the limit", nested(3, 1), `{"a":{"a":{"a":1}}}`},
		{"a leaf past the limit", nested(4, 1), `{"a":{"a":{"a":{"a":"MaxDepthExceeded"}}}}`},
		{"a container past the limit", nested(5, "x"), `{"a":{"a":{"a":{"a":"MaxDepthExceeded"}}}}`},
		{"an empty container at the limit", nested(3, []any{}), `{"a":{"a":{"a":[]}}}`},
		{"a list past the limit", []any{[]any{[]any{[]any{"x", `"]}`}}}}, `[[[["MaxDepthExceeded","MaxDepthExceeded"]]]]`},
		{"strings with brackets", map[string]any{"a": `{[\"`}, `{"a":"{[\\\""}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := safejson.DumpDepth(tt.value, 3)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestDumpDefaultDepth(t *testing.T) {
	t.Parallel()
	got, err := safejson.Dump(nested(101, 1))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), `"a"`) != 101 || !strings.Contains(string(got), `"a":"MaxDepthExceeded"`) {
		t.Errorf("101 levels: %s", got)
	}
	got, _ = safejson.Dump(nested(100, 1))
	if strings.Contains(string(got), "MaxDepthExceeded") {
		t.Errorf("100 levels capped: %s", got)
	}
}
