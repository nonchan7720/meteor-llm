package pytext

import (
	"bytes"
	"encoding/json"
	"slices"
)

// keyOrder is the order of the keys of a JSON value: of its own, and of those of what it holds. A nil one
// has none.
type keyOrder struct {
	keys    []string
	members map[string]*keyOrder
	items   []*keyOrder
}

// orderAt is the order of the value at path in the JSON object raw, nil when it has none.
func orderAt(raw []byte, path []string) *keyOrder {
	for _, k := range path {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		raw = m[k]
	}
	return readOrder(json.NewDecoder(bytes.NewReader(raw)))
}

// readOrder is the order of the next value of dec. A key given twice keeps its first place and its last
// value, as in a Python dict.
func readOrder(dec *json.Decoder) *keyOrder {
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return nil
	}
	switch t {
	case json.Delim('{'):
		o := &keyOrder{members: map[string]*keyOrder{}}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return o
			}
			k, _ := t.(string)
			if _, ok := o.members[k]; !ok {
				o.keys = append(o.keys, k)
			}
			o.members[k] = readOrder(dec)
		}
		_, _ = dec.Token()
		return o
	case json.Delim('['):
		o := &keyOrder{}
		for dec.More() {
			o.items = append(o.items, readOrder(dec))
		}
		_, _ = dec.Token()
		return o
	}
	return nil
}

// of is the keys of m in the order, then its others.
func (o *keyOrder) of(m map[string]any) []string {
	if o == nil || o.members == nil {
		return objectKeyOrder(m)
	}
	keys := make([]string, 0, len(m))
	for _, k := range o.keys {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	return append(keys, slices.DeleteFunc(objectKeyOrder(m), func(k string) bool { _, ok := o.members[k]; return ok })...)
}

func (o *keyOrder) member(k string) *keyOrder {
	if o == nil {
		return nil
	}
	return o.members[k]
}

func (o *keyOrder) item(i int) *keyOrder {
	if o == nil || i >= len(o.items) {
		return nil
	}
	return o.items[i]
}
