package bedrock

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// ApplyGuardrail knows no calls of tools, so their names and arguments are sent as texts, as LiteLLM's
// guardrail_tool_calls.py does: a text for each name, and for each value with its key.

// maxCallDepth is how deeply the arguments of a call may be nested to be checked.
const maxCallDepth = 100

// callText is a text of a call. One of a value may be masked, but for the key before it.
type callText struct {
	text  string
	value bool
	// at is where the value is in the arguments, and prefix the key it has before it.
	at, prefix string
}

// keeps is whether masked, what the guardrail made of the text, can be written back.
func (t callText) keeps(masked string) bool {
	return masked == t.text || t.value && strings.HasPrefix(masked, t.prefix)
}

type (
	// object is a JSON object in the order it was written, in which a key may come twice.
	object []member
	member struct {
		key   string
		value any
	}
	// plain are arguments whose text is no JSON object, list or string.
	plain string
)

var errTooDeep = errors.New("nested too deeply")

// callTexts are the texts of call, false when its arguments are nested too deeply. An empty text is left out,
// as Bedrock takes none.
func callTexts(call guardrail.ToolCall) ([]callText, bool) {
	var out []callText
	if call.Name != "" {
		out = append(out, callText{text: call.Name})
	}
	tree, err := parsed(call.Arguments)
	if err != nil {
		return nil, false
	}
	if tree == nil {
		return out, true
	}
	return nodeTexts(out, tree, "", 0, "")
}

// parsed is the tree of arguments: what their text is in JSON, or else plain; nil for none.
func parsed(arguments any) (any, error) {
	text, ok := arguments.(string)
	if !ok {
		return inOrder(arguments), nil
	}
	if text == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	tree, err := decode(dec, 0)
	if errors.Is(err, errTooDeep) {
		return nil, err
	}
	if _, end := dec.Token(); err != nil || !errors.Is(end, io.EOF) {
		return plain(text), nil
	}
	switch tree.(type) {
	case object, []any, string:
		return tree, nil
	}
	return plain(text), nil
}

// decode reads the next value of dec, its objects in order.
func decode(dec *json.Decoder, depth int) (any, error) {
	if depth > maxCallDepth {
		return nil, errTooDeep
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		out := object{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			value, err := decode(dec, depth+1)
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			out = append(out, member{name, value})
		}
		_, err := dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			value, err := decode(dec, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		_, err := dec.Token()
		return out, err
	}
	return token, nil
}

// inOrder is v with its objects in the order of their keys, as a decoded body keeps no other.
func inOrder(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := object{}
		for _, key := range slices.Sorted(maps.Keys(n)) {
			out = append(out, member{key, inOrder(n[key])})
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = inOrder(child)
		}
		return out
	case json.Number, float64, int:
		return json.Number(pytext.Number(n))
	}
	return v
}

// nodeTexts appends the texts of node, which has key before it in an object.
func nodeTexts(out []callText, node any, at string, depth int, key string) ([]callText, bool) {
	if depth > maxCallDepth {
		return nil, false
	}
	if text := leaf(node); text != "" {
		prefix := ""
		if key != "" {
			prefix = key + ": "
		}
		return append(out, callText{prefix + text, true, at, prefix}), true
	}
	if key != "" {
		out = append(out, callText{text: key})
	}
	var ok bool
	switch n := node.(type) {
	case object:
		for i, m := range n {
			if out, ok = nodeTexts(out, m.value, below(at, i), depth+1, m.key); !ok {
				return nil, false
			}
		}
	case []any:
		for i, child := range n {
			if out, ok = nodeTexts(out, child, below(at, i), depth+1, ""); !ok {
				return nil, false
			}
		}
	}
	return out, true
}

// below is the place of the i-th child of what is at.
func below(at string, i int) string { return at + "/" + strconv.Itoa(i) }

// leaf is the text of a string or a number, "" for anything else.
func leaf(node any) string {
	switch n := node.(type) {
	case string:
		return n
	case plain:
		return string(n)
	case json.Number:
		return n.String()
	}
	return ""
}

// masked is call with what the guardrail made of its texts written into its arguments, which keep their form:
// a text of JSON stays one, and a JSON value one. A masked number becomes a string.
func masked(call guardrail.ToolCall, texts []callText, made []string) guardrail.ToolCall {
	masks := map[string]string{}
	for i, t := range texts {
		if t.value && made[i] != t.text {
			masks[t.at] = strings.TrimPrefix(made[i], t.prefix)
		}
	}
	if len(masks) == 0 {
		return call
	}
	call.Masked = true
	tree, _ := parsed(call.Arguments)
	_, isText := call.Arguments.(string)
	_, isPlain := tree.(plain)
	switch {
	case !isText:
		call.Arguments = withMasks(call.Arguments, masks, "")
	case isPlain:
		call.Arguments = masks[""]
	default:
		var b strings.Builder
		writeMasked(&b, tree, masks, "")
		call.Arguments = b.String()
	}
	return call
}

// withMasks is a copy of the JSON value v with the values at the places of masks replaced.
func withMasks(v any, masks map[string]string, at string) any {
	if text, ok := masks[at]; ok {
		return text
	}
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for i, key := range slices.Sorted(maps.Keys(n)) {
			out[key] = withMasks(n[key], masks, below(at, i))
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = withMasks(child, masks, below(at, i))
		}
		return out
	}
	return v
}

// writeMasked writes node as Python's json.dumps does, with the values at the places of masks replaced.
func writeMasked(b *strings.Builder, node any, masks map[string]string, at string) {
	if text, ok := masks[at]; ok {
		node = text
	}
	switch n := node.(type) {
	case object:
		b.WriteByte('{')
		for i, m := range n {
			if i > 0 {
				b.WriteString(", ")
			}
			pytext.EncodeJSON(b, m.key, ", ", ": ", false)
			b.WriteString(": ")
			writeMasked(b, m.value, masks, below(at, i))
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, child := range n {
			if i > 0 {
				b.WriteString(", ")
			}
			writeMasked(b, child, masks, below(at, i))
		}
		b.WriteByte(']')
	case json.Number:
		b.WriteString(n.String())
	default:
		pytext.EncodeJSON(b, n, ", ", ": ", false)
	}
}

// callKey is the texts of a call as one, by which a session's calls are remembered.
func callKey(texts []callText) string {
	list := make([]any, len(texts))
	for i, t := range texts {
		list[i] = t.text
	}
	var b strings.Builder
	pytext.EncodeJSON(&b, list, ", ", ": ", false)
	return b.String()
}
