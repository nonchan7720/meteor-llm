package mask

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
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
			masked := m.name(name, k)
			if masked != name {
				masked = Unused(masked, n, out)
			}
			out[masked] = m.field(name, n[name], k, n)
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

// Unused is name, numbered when it is the name of a field of one of the objects already: two names may be one
// once they are masked, and no value may be lost.
func Unused[V any](name string, objects ...map[string]V) string {
	used := func(name string) bool {
		return slices.ContainsFunc(objects, func(o map[string]V) bool { _, ok := o[name]; return ok })
	}
	unused := name
	for i := 2; used(unused); i++ {
		unused = name + " " + strconv.Itoa(i)
	}
	return unused
}

// NoText are the fields of an answer, or of what a tool put out, that hold no text of it: ids, kinds, states, and
// what only the API can read, which wants it back as it was.
var NoText = map[string]bool{
	"type": true, "id": true, "tool_use_id": true, "call_id": true, "file_id": true, "container_id": true, "status": true,
	"encrypted_content": true, "encrypted_index": true, "encrypted_stdout": true, "error_code": true, "file_type": true,
	"cache_control": true, "signature": true,
}

// encoded are the objects whose data is a file, or a text that only the API can read.
var encoded = map[string]bool{"base64": true, "image": true, "audio": true, "redacted_thinking": true}

// written are the fields of an object of an API with what someone wrote, of any shape.
var written = map[string]bool{
	"attributes": true, "metadata": true, "input": true, "arguments": true, "structured_content": true, "structuredContent": true,
}

// keeps is whether a client gets the text of the field name of the object of as it is.
func (m *Mask) keeps(name string, of map[string]any) bool {
	kind, _ := of["type"].(string)
	return m.client && (NoText[name] || name == "data" && encoded[kind])
}

// field is the value v of the field name of the object of, a value of the kind k.
func (m *Mask) field(name string, v any, k kind, of map[string]any) any {
	s, isText := v.(string)
	switch k {
	case object:
		_, isList := v.([]any)
		_, isMap := v.(map[string]any)
		switch {
		case name == "usage":
			// counts, at any depth
			return m.value(v, finding)
		case isText && (names[name] || m.keeps(name, of)):
			return s
		case isText && ids[name]:
			return m.ID(s)
		case objects[name], isList && (name == "input" || name == "output"), m.client && !written[name] && (isList || isMap):
			return m.value(v, object)
		case isMap || isList || isText:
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

// jsonText is s without the words, still JSON when it is.
func (m *Mask) jsonText(s string) string { return m.textOf(s, nil) }

// textOf is jsonText, for what a tool is called with if declared is not nil: see Arguments.
func (m *Mask) textOf(s string, declared map[string]bool) string {
	found := m.spans(s, false)
	if len(found) == 0 {
		return s
	}
	holds := strings.IndexAny(strings.TrimSpace(s), "{[") == 0
	if declared == nil && !holds || !json.Valid([]byte(s)) {
		// a text of its own, as a number is
		return without(s, found)
	}
	j := jsonMask{m: m, text: s, found: found, declared: declared, dec: json.NewDecoder(strings.NewReader(s))}
	j.dec.UseNumber()
	j.value()
	return j.out.String() + s[j.copied:]
}

// Arguments is a copy of v, what a tool is called with, without the words: an object, its JSON or a text. The names
// of its fields that are declared are the tool's, so they stay.
func (m *Mask) Arguments(v any, declared map[string]bool) any {
	if m == nil {
		return v
	}
	if declared == nil {
		declared = map[string]bool{}
	}
	if s, ok := v.(string); ok {
		return m.textOf(s, declared)
	}
	var b strings.Builder
	if write(&b, v) != nil {
		return v
	}
	masked := m.textOf(b.String(), declared)
	if masked == b.String() {
		return v
	}
	dec := json.NewDecoder(strings.NewReader(masked))
	dec.UseNumber()
	var out any
	if dec.Decode(&out) != nil {
		return Redacted
	}
	return out
}

// jsonMask masks JSON value by value, so that it stays JSON, and leaves the rest of it as it is written.
type jsonMask struct {
	m *Mask
	// text is the JSON, and found where the words are in the rest of it
	text  string
	found []span
	// declared are the names that stay, nil when this is not what a tool is called with
	declared map[string]bool
	dec      *json.Decoder
	out      strings.Builder
	// copied is how much of text is in out
	copied int
}

// next is the next token of the JSON, and where it is.
func (j *jsonMask) next() (json.Token, int, int) {
	start := int(j.dec.InputOffset())
	t, _ := j.dec.Token()
	for strings.IndexByte(" \t\r\n,:", j.text[start]) >= 0 {
		start++
	}
	return t, start, int(j.dec.InputOffset())
}

// value masks the next value.
func (j *jsonMask) value() {
	t, start, end := j.next()
	switch v := t.(type) {
	case json.Delim:
		// whether each name is one that was masked
		names := map[string]bool{}
		for j.dec.More() {
			if v == '{' {
				j.name(names)
			}
			j.value()
		}
		j.next()
	case string:
		masked := j.m.jsonText(v)
		if masked == v && j.touched(start, end) {
			masked = Redacted
		}
		if masked != v {
			j.put(masked, start, end)
		}
	case json.Number:
		if j.touched(start, end) {
			j.put(Redacted, start, end)
		}
	}
}

// name masks the next name of a field of an object that has names already.
func (j *jsonMask) name(names map[string]bool) {
	t, start, end := j.next()
	name, _ := t.(string)
	masked := name
	if !j.declared[name] {
		masked = j.m.Text(name)
	}
	if masked == name && j.declared == nil && j.touched(start, end) {
		masked = Redacted
	}
	if masked != name || names[name] {
		name = Unused(masked, names)
		j.put(name, start, end)
		names[name] = true
		return
	}
	names[name] = false
}

// touched is whether a word is in the token from start to end, whole or in part: it may run over several.
func (j *jsonMask) touched(start, end int) bool {
	for len(j.found) > 0 && int(j.found[0].end) <= start {
		j.found = j.found[1:]
	}
	return len(j.found) > 0 && int(j.found[0].start) < end
}

// put writes s in the place of what is from start to end.
func (j *jsonMask) put(s string, start, end int) {
	j.out.WriteString(j.text[j.copied:start])
	_ = write(&j.out, s)
	j.copied = end
}

// write writes the JSON of v to b.
func write(b *strings.Builder, v any) error {
	var text strings.Builder
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	b.WriteString(strings.TrimSuffix(text.String(), "\n"))
	return nil
}

// JSON is data, of JSON of an API or else plain text, without the words.
func (m *Mask) JSON(data []byte) []byte {
	if m == nil || len(data) == 0 {
		return data
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return []byte(m.Text(string(data)))
	}
	masked := m.value(v, object)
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
