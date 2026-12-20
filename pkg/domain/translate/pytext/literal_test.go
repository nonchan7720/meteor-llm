package pytext_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Literal reads what CPython's repr() writes (the pairs are CPython's repr and json.dumps of one
// value) as encoding/json reads the JSON: tuples as lists, numbers as json.Number.
func TestLiteral(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ repr, json string }{
		{"{'exception_received': 'it\\'s \"x\" \\\\n é\\n\\t\\x00\\u2028😀', 'status_code': '429', 'timestamp': 1765976820.4021437, 'cooldown_time': 5}", "{\"exception_received\": \"it's \\\"x\\\" \\\\n \\u00e9\\n\\t\\u0000\\u2028\\ud83d\\ude00\", \"status_code\": \"429\", \"timestamp\": 1765976820.4021437, \"cooldown_time\": 5}"},
		{"{'a': [1, -2, 3.5, -0.0, 1e+16, 1.5e-05, True, False, None, (1, 'x'), ()], 'b': {}, 'c': ''}", "{\"a\": [1, -2, 3.5, -0.0, 1e+16, 1.5e-05, true, false, null, [1, \"x\"], []], \"b\": {}, \"c\": \"\"}"},
		{"{'is_healthy': False, 'reason': \"don't\"}", "{\"is_healthy\": false, \"reason\": \"don't\"}"},
	} {
		var want any
		d := json.NewDecoder(strings.NewReader(tc.json))
		d.UseNumber()
		if err := d.Decode(&want); err != nil {
			t.Fatal(err)
		}
		got, err := pytext.Literal(tc.repr)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Literal(%s) = %#v, %v; want %#v", tc.repr, got, err, want)
		}
	}
}

// What is not a literal of these types is an error.
func TestLiteralErrors(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "{", "{'a' 1}", "{'a': 1,,}", "'x", "[1] 2", "foo", "{1: 2}", "'\\q", "1_000", "'\\U00110000'", "'\\Uffffffff'"} {
		if v, err := pytext.Literal(s); err == nil {
			t.Errorf("Literal(%q) = %#v, want an error", s, v)
		}
	}
}
