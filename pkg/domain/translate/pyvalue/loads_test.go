package pyvalue

import (
	"encoding/json"
	"os"
	"testing"
)

// TestLoadsError compares LoadsError with CPython 3.13's json.loads (testdata/loads.json, recorded
// by the standard library alone: the inputs and the str of the JSONDecodeError each raised, null
// for an input it decodes; testdata/gen/loads.py).
func TestLoadsError(t *testing.T) {
	b, err := os.ReadFile("testdata/loads.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In  string  `json:"in"`
		Err *string `json:"err"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got := LoadsError(c.In)
		switch {
		case c.Err == nil && got != nil:
			t.Errorf("%q: %v, want no error", c.In, got)
		case c.Err != nil && got == nil:
			t.Errorf("%q: no error, want %q", c.In, *c.Err)
		case c.Err != nil && got.Error() != *c.Err:
			t.Errorf("%q: %q, want %q", c.In, got.Error(), *c.Err)
		}
	}
}

func TestLoadsType(t *testing.T) {
	for doc, want := range map[string]string{
		` {"a":1} `: "dict", `[]`: "list", `"x"`: "str", `null`: "NoneType", `true`: "bool", `false`: "bool",
		`NaN`: "float", `-Infinity`: "float", `Infinity`: "float", `1`: "int", `-10`: "int", `1.5`: "float", `1e3`: "float",
	} {
		if got := LoadsType(doc); got != want {
			t.Errorf("%s: %s, want %s", doc, got, want)
		}
	}
}
