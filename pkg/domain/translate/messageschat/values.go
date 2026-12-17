package messageschat

import (
	"maps"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are json.Number; float64 and Go
// integers are accepted too) the way LiteLLM's Python reads them.

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// get is Python's dict.get(key, def).
func get(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// or is Python's `v or def`.
func or(v, def any) any {
	if jsonvalue.Truthy(v) {
		return v
	}
	return def
}

// copy is Python's {**m}: a shallow copy.
func copy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	maps.Copy(out, m)
	return out
}

// with is Python's {**m, key: value}.
func with(m map[string]any, key string, value any) map[string]any {
	out := copy(m)
	out[key] = value
	return out
}

// equal compares two JSON values as Python's == does.
func equal(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, present := y[k]
			if !present || !equal(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	if jsonvalue.IsNumber(a) && jsonvalue.IsNumber(b) {
		fa, _ := jsonvalue.Float(a)
		fb, _ := jsonvalue.Float(b)
		return fa == fb
	}
	return a == b
}

// items are the items LiteLLM reads from the field it loops over: an array's items, a string's characters, an
// object's keys. Any other value fails (500).
func items(field string, value any) ([]any, error) {
	switch v := value.(type) {
	case []any:
		return v, nil
	case string:
		out := make([]any, 0, len(v))
		for _, r := range v {
			out = append(out, string(r))
		}
		return out, nil
	case map[string]any:
		keys := jsonvalue.SortedKeys(v)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = k
		}
		return out, nil
	}
	return nil, invalid(field, "an array", value)
}
