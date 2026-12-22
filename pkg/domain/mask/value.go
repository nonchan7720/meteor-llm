package mask

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// names are the fields of an object of an API whose text says what it is, one of a few that the API has.
var names = map[string]bool{
	"object": true, "type": true, "role": true, "model": true, "status": true, "finish_reason": true, "stop_reason": true,
}

// ids are the fields of an object of an API that name another. A client may choose them, so only a word that no
// id has by chance is taken out.
var ids = map[string]bool{
	"id": true, "call_id": true, "tool_call_id": true, "tool_use_id": true, "item_id": true, "response_id": true,
	"previous_response_id": true, "file_id": true, "container_id": true,
}

// objects are the fields of an object of an API that hold others of it. What is in any other field is what the
// client, the model or a tool wrote, of any shape: a tool's input, metadata.
var objects = map[string]bool{
	"messages": true, "choices": true, "message": true, "delta": true, "content": true, "system": true, "tool_calls": true,
	"function": true, "function_call": true, "custom": true, "item": true, "response": true, "part": true, "content_block": true,
	"summary": true, "error": true, "tools": true, "annotations": true, "annotation": true, "url_citation": true,
	"citations": true, "citation": true, "reasoning": true, "source": true, "tool_choice": true, "text": true, "format": true,
	"response_format": true, "image_url": true, "file": true, "thinking_blocks": true, "provider_specific_fields": true,
}

// kind is what a value is.
type kind int

const (
	// free is what someone wrote: no field of it is exempt, nor is the name of one.
	free kind = iota
	// object is an object of an API, or a list of them.
	object
	// finding is what a guardrail answered, at any depth.
	finding
)

// Value is a copy of v, of an API (a request, an answer, an event, an error), without the words. The fields that
// name things of the API are exempt at their places in it.
func (m *Mask) Value(v any) any { return m.value(v, object) }

// Free is a copy of v, which someone wrote, without the words.
func (m *Mask) Free(v any) any { return m.value(v, free) }

// Finding is a copy of v, what a guardrail answered, without the words.
func (m *Mask) Finding(v any) any { return m.value(v, finding) }

// Map is Value of an object, nil of none.
func (m *Mask) Map(v map[string]any) map[string]any {
	out, _ := m.Value(v).(map[string]any)
	return out
}

func (m *Mask) value(v any, k kind) any {
	if m == nil {
		return v
	}
	switch n := v.(type) {
	case nil, bool:
		return v
	case string:
		return m.jsonText(n)
	case json.Number, float64, int, int64:
		// a usage has numbers too, of an API: what is masked in one is one that somebody wrote
		if b, err := json.Marshal(n); k == free && err == nil && m.Text(string(b)) != string(b) {
			return Redacted
		}
		return v
	case map[string]any:
		if n == nil {
			return v
		}
		out := make(map[string]any, len(n))
		for _, name := range slices.Sorted(maps.Keys(n)) {
			out[m.name(name, k)] = m.field(name, n[name], k)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = m.value(child, k)
		}
		return out
	case []map[string]any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = m.value(child, k)
		}
		return out
	}
	// another type: it is kept unless its JSON has a word
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var plain any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&plain) != nil {
		return v
	}
	if masked := m.value(plain, k); !reflect.DeepEqual(masked, plain) {
		return masked
	}
	return v
}

// name is the name of a field, without the words where someone chose it.
func (m *Mask) name(name string, k kind) string {
	if k == free {
		return m.Text(name)
	}
	return m.ID(name)
}

// field is the value v of the field name of a value of the kind k.
func (m *Mask) field(name string, v any, k kind) any {
	s, isText := v.(string)
	switch k {
	case object:
		_, isList := v.([]any)
		switch {
		case name == "usage":
			// counts, at any depth
			return m.value(v, finding)
		case isText && names[name]:
			return s
		case isText && ids[name]:
			return m.ID(s)
		case objects[name] || isList && (name == "input" || name == "output"):
			return m.value(v, object)
		}
		if _, isMap := v.(map[string]any); isMap || isList || isText {
			return m.value(v, free)
		}
		// a number of the API: a limit, a count
		return v
	case finding:
		if isText && (name == "action" || name == "type") {
			return s
		}
		return m.value(v, finding)
	}
	return m.value(v, free)
}

// DropLogprobs empties the log probabilities in v, an answer or an event of one: they spell a text token by token,
// as it was before it was masked. It reports whether there were any.
func DropLogprobs(v any) bool {
	dropped := false
	switch n := v.(type) {
	case map[string]any:
		for name, child := range n {
			if name != "logprobs" {
				if objects[name] || name == "output" {
					dropped = DropLogprobs(child) || dropped
				}
				continue
			}
			if list, ok := child.([]any); ok && len(list) > 0 {
				n[name], dropped = []any{}, true
			} else if !ok && child != nil {
				n[name], dropped = nil, true
			}
		}
	case []any:
		for _, child := range n {
			dropped = DropLogprobs(child) || dropped
		}
	}
	return dropped
}

// jsonText is s without the words, still JSON when it is: a number becomes a string.
func (m *Mask) jsonText(s string) string {
	out := m.Text(s)
	if out == s || !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") || json.Valid([]byte(out)) || !json.Valid([]byte(s)) {
		return out
	}
	return string(m.jsonOf([]byte(s), free))
}

// JSON is data, of JSON of an API or else plain text, without the words.
func (m *Mask) JSON(data []byte) []byte { return m.jsonOf(data, object) }

func (m *Mask) jsonOf(data []byte, k kind) []byte {
	if m == nil || len(data) == 0 {
		return data
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return []byte(m.Text(string(data)))
	}
	masked := m.value(v, k)
	if reflect.DeepEqual(v, masked) {
		return data
	}
	after, err := json.Marshal(masked)
	if err != nil {
		return []byte(m.Text(string(data)))
	}
	return after
}

// Err is err without the words, of the same kind; err itself when it has none.
func (m *Mask) Err(err error) error {
	if m == nil || err == nil {
		return err
	}
	same := m.Text(err.Error()) == err.Error()
	se, ok := errors.AsType[*hook.ServiceError](err)
	if same && (!ok || bytes.Equal(m.JSON(se.Body), se.Body)) {
		return err
	}
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		out := *he
		out.Detail = m.Finding(he.Detail)
		return &out
	}
	if ok {
		out := *se
		out.Message = m.Text(se.Message)
		out.Body = m.JSON(se.Body)
		out.Fields = m.Map(se.Fields)
		return &out
	}
	if me, ok := errors.AsType[*hook.ModifyResponseError](err); ok {
		out := *me
		out.Message = m.Text(me.Message)
		out.OriginalResponse = m.Map(me.OriginalResponse)
		return &out
	}
	return errors.New(m.Text(err.Error()))
}
