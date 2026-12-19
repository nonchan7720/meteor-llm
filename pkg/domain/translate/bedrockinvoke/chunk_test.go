package bedrockinvoke

import (
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// TestDecodeChunk: a chunk is a JSON object; another chunk fails with an error naming what is wrong
// with it, which ends the stream.
func TestDecodeChunk(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ in, err string }{
		{`{"type":"ping"}`, ""},
		{` {"type":"ping"} `, ""},
		{`not json`, "the Bedrock chunk is not valid JSON: invalid character 'o' in literal null (expecting 'u')"},
		{`{"type":"content_block_delta", "index":0,`, "the Bedrock chunk is not valid JSON: unexpected end of JSON input"},
		{`{"type":"ping"} {"a":"é"}`, "the Bedrock chunk is not valid JSON: invalid character '{' after top-level value"},
		{`{"type":"ping","x":NaN}`, "the Bedrock chunk is not valid JSON: invalid character 'N' looking for beginning of value"},
		{"\xff", "the Bedrock chunk is not valid JSON: invalid character '\\xff' looking for beginning of value"},
		{`[1]`, "the Bedrock chunk is a JSON array, not an object"},
		{`"x"`, "the Bedrock chunk is a JSON string, not an object"},
		{`-1.5e3`, "the Bedrock chunk is a JSON number, not an object"},
		{`null`, "the Bedrock chunk is a JSON null, not an object"},
		{`true`, "the Bedrock chunk is a JSON boolean, not an object"},
	} {
		got, err := DecodeChunk([]byte(tt.in))
		switch {
		case tt.err == "" && (err != nil || got["type"] != "ping"):
			t.Errorf("%s: %v %v", tt.in, got, err)
		case tt.err != "" && (err == nil || err.Error() != tt.err):
			t.Errorf("%s: error %v, want %q", tt.in, err, tt.err)
		case err != nil && len(translatetest.Pythonisms(err.Error())) > 0:
			t.Errorf("%s: %v", tt.in, err)
		}
	}
	// numbers keep their text
	got, err := DecodeChunk([]byte(`{"type":"ping","n":12345678901234567890}`))
	if err != nil || !strings.HasPrefix(string(got["n"].(interface{ String() string }).String()), "12345678901234567890") {
		t.Errorf("%v %v", got, err)
	}
}
