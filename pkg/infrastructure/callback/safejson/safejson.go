// Package safejson encodes a log payload as LiteLLM's safe_dumps does for the callbacks that use
// it (generic_api, datadog): a value nested deeper than MaxDepth is replaced by "MaxDepthExceeded".
package safejson

import (
	"bytes"
	"encoding/json"
)

// MaxDepth is LiteLLM's DEFAULT_MAX_RECURSE_DEPTH: the encoded value is depth 0, what it holds 1.
const MaxDepth = 100

// exceeded replaces a value nested deeper than the limit.
const exceeded = `"MaxDepthExceeded"`

// Marshal encodes v as JSON, capped at MaxDepth.
func Marshal(v any) ([]byte, error) {
	return MarshalDepth(v, MaxDepth)
}

// MarshalDepth encodes v as JSON, replacing each value deeper than limit by "MaxDepthExceeded".
func MarshalDepth(v any, limit int) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || nesting(b) <= limit {
		return b, err
	}
	c := capper{in: b, limit: limit}
	c.value(0, 0)
	return c.out.Bytes(), nil
}

// nesting is how many containers the deepest point of b is inside; no value is deeper than that.
func nesting(b []byte) int {
	depth, deepest := 0, 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = skipString(b, i) - 1
		case '{', '[':
			depth++
			deepest = max(deepest, depth)
		case '}', ']':
			depth--
		}
	}
	return deepest
}

// capper copies compact JSON (as encoding/json writes it), replacing the values that are too deep.
type capper struct {
	in    []byte
	out   bytes.Buffer
	limit int
}

// value copies the value at i, which is at depth, and returns where it ends.
func (c *capper) value(i, depth int) int {
	if depth > c.limit {
		c.out.WriteString(exceeded)
		return skipValue(c.in, i)
	}
	switch open := c.in[i]; open {
	case '{', '[':
		end := byte(']')
		if open == '{' {
			end = '}'
		}
		c.out.WriteByte(open)
		i++
		for c.in[i] != end {
			if open == '{' {
				k := skipString(c.in, i) + 1 // the key and its colon
				c.out.Write(c.in[i:k])
				i = k
			}
			i = c.value(i, depth+1)
			if c.in[i] == ',' {
				c.out.WriteByte(',')
				i++
			}
		}
		c.out.WriteByte(end)
		return i + 1
	default:
		j := skipValue(c.in, i)
		c.out.Write(c.in[i:j])
		return j
	}
}

// skipValue returns where the value at i ends.
func skipValue(b []byte, i int) int {
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for ; i < len(b); i++ {
			switch b[i] {
			case '"':
				i = skipString(b, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return i
	default:
		for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ']' {
			i++
		}
		return i
	}
}

// skipString returns where the string starting at i (its opening quote) ends.
func skipString(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return i
}
