package openaichat

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Where LiteLLM writes text from a JSON value it decoded itself (the arguments of a call it splits
// out of multi_tool_use.parallel, the openai SDK's message for an error body), Python keeps the
// keys in the order they came. A decoded Go map has lost that order, so those values are decoded
// here into orderedObject and written back key by key.

// orderedObject is a JSON object with its keys in the order Python's json.loads keeps them: a
// repeated key keeps its first place and takes its last value.
type orderedObject struct {
	keys   []string
	values map[string]any
}

func (o orderedObject) get(key string) (any, bool) {
	v, ok := o.values[key]
	return v, ok
}

var errTrailingData = errors.New("trailing data after JSON value")

// decodeOrdered is json.loads(text): objects come back as orderedObject, numbers as json.Number.
func decodeOrdered(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeOrderedValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errTrailingData
	}
	return v, nil
}

// maxDepth is how deep a value may nest, as in encoding/json: Decoder.Token itself has no limit, and
// a stack that overflows ends the whole process.
const maxDepth = 10000

func decodeOrderedValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("the JSON value nests too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := orderedObject{values: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				v, err := decodeOrderedValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				if _, seen := obj.values[key]; !seen {
					obj.keys = append(obj.keys, key)
				}
				obj.values[key] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			list := []any{}
			for dec.More() {
				v, err := decodeOrderedValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, errors.New("unexpected JSON delimiter")
	default:
		return tok, nil
	}
}

// dumpsOrdered is json.dumps(v) of a value decodeOrdered read (separators ", " and ": ",
// ensure_ascii), keys in their order.
func dumpsOrdered(v any) string {
	var b bytes.Buffer
	writeOrdered(&b, v, pytext.Dumps)
	return b.String()
}

// reprOrdered is Python's repr() of a value decodeOrdered read, keys in their order.
func reprOrdered(v any) string {
	var b bytes.Buffer
	writeOrdered(&b, v, pytext.Repr)
	return b.String()
}

func writeOrdered(b *bytes.Buffer, v any, scalar func(any) string) {
	switch x := v.(type) {
	case orderedObject:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(scalar(k))
			b.WriteString(": ")
			writeOrdered(b, x.values[k], scalar)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeOrdered(b, e, scalar)
		}
		b.WriteByte(']')
	default:
		b.WriteString(scalar(v))
	}
}
