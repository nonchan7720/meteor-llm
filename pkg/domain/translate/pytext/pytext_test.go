package pytext_test

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Each function writes what CPython writes for the same value.
func TestPythonText(t *testing.T) {
	obj := map[string]any{"b": []any{true, nil, "it's"}, "a": json.Number("1")}
	for _, tc := range []struct{ got, want string }{
		{pytext.Str("x"), "x"},
		{pytext.Str(obj), `{'a': 1, 'b': [True, None, "it's"]}`},
		{pytext.Repr("x"), `'x'`},
		{pytext.Dumps(map[string]any{"b": json.Number("1"), "a": "é"}), `{"a": "\u00e9", "b": 1}`},
		{pytext.DumpsCompact([]any{"a", json.Number("2.5")}), `["a",2.5]`},
		{pytext.PydanticJSON(map[string]any{"a": "é"}), `{"a":"é"}`},
		{pytext.FloatRepr(1), "1.0"},
		{pytext.FloatRepr(1e16), "1e+16"},
		{pytext.FloatRepr(0.0001), "0.0001"},
		{pytext.FloatRepr(0.00001), "1e-05"},
		{pytext.Strip("\x1c a \n"), "a"},
		{pytext.RStrip(" a \t"), " a"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %s, want %s", tc.got, tc.want)
		}
	}
	if _, ok := pytext.Int(1.0); ok {
		t.Error("a float is not a Python int")
	}
	if i, ok := pytext.Int(json.Number("3")); !ok || i != 3 {
		t.Errorf("Int(3) = %d, %v", i, ok)
	}
}
