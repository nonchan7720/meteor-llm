package bedrockinvoke

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// errNonFinite is a chunk Python decodes but JSON cannot hold: LiteLLM relays its NaN or Infinity.
var errNonFinite = errors.New("the Bedrock chunk holds NaN or Infinity, which meteor-llm does not relay")

// DecodeChunk decodes the bytes of an InvokeModelWithResponseStream chunk as LiteLLM's relay does
// (json.loads, then pop of the invocation metrics): a chunk it cannot read fails with the message of
// the exception Python raises, which LiteLLM ends the stream with.
func DecodeChunk(b []byte) (map[string]any, error) {
	text := string([]rune(string(b))) // each invalid byte becomes U+FFFD
	if err := pyvalue.LoadsError(text); err != nil {
		return nil, err
	}
	doc := strings.TrimLeft(text, " \t\n\r")
	switch {
	case strings.HasPrefix(doc, "{"):
	case strings.HasPrefix(doc, "["):
		return nil, errors.New("pop expected at most 1 argument, got 2")
	default:
		return nil, fmt.Errorf("'%s' object has no attribute 'pop'", pyScalarType(doc))
	}
	var chunk map[string]any
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	if err := dec.Decode(&chunk); err != nil {
		return nil, errNonFinite
	}
	return chunk, nil
}

// pyScalarType is the Python type of the JSON scalar a document (Python accepts) starts with.
func pyScalarType(doc string) string {
	switch doc[0] {
	case '"':
		return "str"
	case 'n':
		return "NoneType"
	case 't', 'f':
		return "bool"
	case 'N', 'I':
		return "float"
	}
	number := strings.TrimRight(doc, " \t\n\r")
	if strings.ContainsAny(number, ".eEI") {
		return "float"
	}
	return "int"
}
