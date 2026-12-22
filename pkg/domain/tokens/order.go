package tokens

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// keyOrder tells the order of the keys of body's objects: that of the JSON it was decoded from
// (sent), as a Python dict keeps it (a repeated key at its first place), then those sent does not
// have, sorted. body may have been changed since: an object is found by where it is.
func keyOrder(body map[string]any, sent []byte) func(map[string]any) []string {
	orders := map[uintptr][]string{}
	dec := json.NewDecoder(bytes.NewReader(sent))
	dec.UseNumber()
	_ = readOrder(dec, body, orders)
	return func(m map[string]any) []string {
		var out []string
		for _, k := range orders[reflect.ValueOf(m).Pointer()] {
			if _, ok := m[k]; ok {
				out = append(out, k)
			}
		}
		if len(out) == len(m) {
			return out
		}
		seen := make(map[string]bool, len(out))
		for _, k := range out {
			seen[k] = true
		}
		return append(out, slices.DeleteFunc(jsonvalue.SortedKeys(m), func(k string) bool { return seen[k] })...)
	}
}

// readOrder reads the next value of dec, which v was decoded from, and notes the keys of its objects
// by the map that holds each.
func readOrder(dec *json.Decoder, v any, orders map[uintptr][]string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		m, _ := v.(map[string]any)
		var keys []string
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := tok.(string)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
			if err := readOrder(dec, m[k], orders); err != nil {
				return err
			}
		}
		if m != nil {
			orders[reflect.ValueOf(m).Pointer()] = keys
		}
	case json.Delim('['):
		list, _ := v.([]any)
		for i := 0; dec.More(); i++ {
			var e any
			if i < len(list) {
				e = list[i]
			}
			if err := readOrder(dec, e, orders); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // the end of the object or list
	return err
}
