package messageschat

import (
	"maps"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are json.Number; float64 and Go
// integers are accepted too) the way LiteLLM's Python reads them.

func mcMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mcList(v any) []any {
	l, _ := v.([]any)
	return l
}

func mcString(v any) string {
	s, _ := v.(string)
	return s
}

// mcGet is Python's dict.get(key, def).
func mcGet(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// mcOr is Python's `v or def`.
func mcOr(v, def any) any {
	if pyvalue.Truthy(v) {
		return v
	}
	return def
}

// mcCopy is Python's {**m}: a shallow copy.
func mcCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	maps.Copy(out, m)
	return out
}

// mcWith is Python's {**m, key: value}.
func mcWith(m map[string]any, key string, value any) map[string]any {
	out := mcCopy(m)
	out[key] = value
	return out
}

// mcEqual compares two JSON values as Python's == does.
func mcEqual(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, present := y[k]
			if !present || !mcEqual(v, w) {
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
			if !mcEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	if pyvalue.IsNumber(a) && pyvalue.IsNumber(b) {
		fa, _ := pyvalue.Float(a)
		fb, _ := pyvalue.Float(b)
		return fa == fb
	}
	return a == b
}

// mcItems are the items LiteLLM reads from the field it loops over: an array's items, a string's characters, an
// object's keys. Any other value fails (500).
func mcItems(field string, value any) ([]any, error) {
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
		keys := pyvalue.SortedKeys(v)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = k
		}
		return out, nil
	}
	return nil, mcInvalid(field, "an array", value)
}
