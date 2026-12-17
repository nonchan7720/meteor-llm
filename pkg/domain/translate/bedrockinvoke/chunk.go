package bedrockinvoke

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// DecodeChunk decodes the bytes of an InvokeModelWithResponseStream chunk, a JSON object (numbers
// kept as json.Number). A chunk that is not one fails, which ends the stream; LiteLLM's relay fails
// on the same chunks, but for NaN and Infinity, which Python's json reads.
func DecodeChunk(b []byte) (map[string]any, error) {
	var raw json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("the Bedrock chunk is not valid JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("the Bedrock chunk is not valid JSON: %w", err)
	}
	chunk, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the Bedrock chunk is a JSON %s, not an object", jsonvalue.JSONType(v))
	}
	return chunk, nil
}
