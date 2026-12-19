package jsonvalue

import (
	"encoding/json"
	"testing"
)

func TestJSONType(t *testing.T) {
	t.Parallel()
	for v, want := range map[any]string{nil: "null", true: "boolean", "s": "string", json.Number("1"): "number", 1.5: "number"} {
		if got := JSONType(v); got != want {
			t.Errorf("JSONType(%#v) = %s, want %s", v, got, want)
		}
	}
	if JSONType([]any{}) != "array" || JSONType(map[string]any{}) != "object" {
		t.Error("JSONType of an array or an object")
	}
}
