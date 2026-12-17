package bedrockinvoke

import "testing"

// TestDecodeChunk: a chunk is decoded as LiteLLM's relay decodes it; a chunk it cannot read fails
// with the message of the exception Python raises (json.loads, then dict.pop on the value).
func TestDecodeChunk(t *testing.T) {
	for _, tt := range []struct{ in, err string }{
		{`{"type":"ping"}`, ""},
		{` {"type":"ping"} `, ""},
		{`not json`, "Expecting value: line 1 column 1 (char 0)"},
		{`{"type":"content_block_delta", "index":0,`, "Expecting property name enclosed in double quotes: line 1 column 42 (char 41)"},
		{`{"type":"ping"} {"a":"é"}`, "Extra data: line 1 column 17 (char 16)"},
		{`[1]`, "pop expected at most 1 argument, got 2"},
		{`"x"`, "'str' object has no attribute 'pop'"},
		{`1`, "'int' object has no attribute 'pop'"},
		{`-1.5e3`, "'float' object has no attribute 'pop'"},
		{`NaN`, "'float' object has no attribute 'pop'"},
		{`null`, "'NoneType' object has no attribute 'pop'"},
		{`true`, "'bool' object has no attribute 'pop'"},
		{`{"type":"ping","x":NaN}`, "the Bedrock chunk holds NaN or Infinity, which meteor-llm does not relay"},
	} {
		got, err := DecodeChunk([]byte(tt.in))
		switch {
		case tt.err == "" && (err != nil || got["type"] != "ping"):
			t.Errorf("%s: %v %v", tt.in, got, err)
		case tt.err != "" && (err == nil || err.Error() != tt.err):
			t.Errorf("%s: error %v, want %q", tt.in, err, tt.err)
		}
	}
}
