package apiformat

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
)

// The fields of a request beside its messages that hold words for the model: the answer the client predicts, what a
// schema of the answer says, and any field the proxy does not know, which a translated call passes on as it is. A
// guardrail reads them whichever API the client calls, since allowed_openai_params lets any of them through, which is
// wider than LiteLLM.
//
// The definitions of tools and functions are not among them: a guardrail reads those when it is set to.

// besideMessagesSlots are the texts of those fields of body.
func besideMessagesSlots(callType hook.CallType, body map[string]any) []Slot {
	slots := fieldWords(body, "prediction", nil)
	if items, ok := body["instructions"].([]any); ok && callType == hook.CallTypeResponses {
		// not a text but a list of messages, as the input is
		texts, _ := responsesRequestSlots(map[string]any{"input": items})
		slots = append(slots, texts...)
	}
	text, _ := asMap(body["text"])
	config, _ := asMap(body["output_config"])
	for _, format := range []any{body["response_format"], text["format"], body["output_format"], config["format"]} {
		slots = append(slots, schemaSlots(format, false)...)
	}
	slots = append(slots, fieldWords(body, "web_search_options", nil)...)
	if compaction, ok := asMap(body["compaction"]); ok {
		slots = append(slots, fieldWords(compaction, "instructions", nil)...)
	}
	for _, k := range slices.Sorted(maps.Keys(body)) {
		if passedOnUnknown(callType, k) {
			slots = append(slots, fieldWords(body, k, nil)...)
		}
	}
	for _, m := range asList(body["messages"]) {
		// the name of who says a message, unless it is an identifier, as a function's name is
		if msg, ok := asMap(m); ok {
			slots = append(slots, fieldWords(msg, "name", isIdentifier)...)
		}
	}
	return slots
}

// settled are the fields that are no parameter of the APIs LiteLLM knows by name, and hold no words for a model or
// are read elsewhere.
var settled = []string{
	"messages", "system", "prompt", "extra_body", "context_window_fallbacks", // read elsewhere
	"conversation", "thread", "betas", "anthropic_beta", "guardrailConfig", "user_config", "policies",
}

// passedOnUnknown is whether a call may send the provider the field k though it is no parameter of its API.
func passedOnUnknown(callType hook.CallType, k string) bool {
	switch k {
	case "input", "instructions":
		// a prompt to the Responses API alone, which reads them with its messages
		return callType != hook.CallTypeResponses
	}
	return chatparams.PassedOn(k) && !nativeparams.IsResponsesParam(k) && !nativeparams.IsMessagesParam(k) && !slices.Contains(settled, k)
}

// identifier is a word that is a name, a key or a setting, and no prose.
var identifier = regexp.MustCompile(`^[A-Za-z0-9_$#/.:-]{1,64}$`)

// isIdentifier is whether s is an identifier. One with the digits of a phone number is none: it may be one.
func isIdentifier(s string) bool {
	digits := 0
	for _, r := range s {
		if '0' <= r && r <= '9' {
			digits++
		}
	}
	return digits < 7 && identifier.MatchString(s)
}

// settings are the fields whose value, an identifier, says what the object they are in is, not what the client wants
// to say.
var settings = map[string]bool{"type": true, "search_context_size": true}

// secretName is the name of a field that holds a credential, which a guardrail is not given.
var secretName = regexp.MustCompile(`(?i)authorization|cookie|passw(or)?d|secret|credential|(^|[-_])token$|(^|[-_])api[-_]?key$|[-_]key$`)

// field is a field of an object. Its name may be masked, as its value may.
type field struct {
	of   map[string]any
	name string
}

func (f *field) set(s string) { f.of[f.name] = s }

// rename gives the field another name. One that is taken gets a number, so that no field is lost.
func (f *field) rename(name string) {
	if name == f.name {
		return
	}
	v := f.of[f.name]
	delete(f.of, f.name)
	f.name = name
	for i := 2; ; i++ {
		if _, taken := f.of[f.name]; !taken {
			break
		}
		f.name = name + "_" + strconv.Itoa(i)
	}
	f.of[f.name] = v
}

// nameSlots is the name of a field that the client made up, which reaches the model as a text does: none when it is
// an identifier.
func (f *field) nameSlots() []Slot { return word(f.name, isIdentifier, f.rename) }

// words are the texts of the field, itself one or at any depth in it, but for those skip says are none and the
// settings.
func (f *field) words(skip func(string) bool) []Slot {
	if secretName.MatchString(f.name) {
		return nil
	}
	text, ok := f.of[f.name].(string)
	if !ok {
		return wordsIn(f.of[f.name], skip)
	}
	if settings[f.name] && isIdentifier(text) {
		return nil
	}
	return word(text, skip, f.set)
}

func fieldWords(m map[string]any, key string, skip func(string) bool) []Slot {
	return (&field{m, key}).words(skip)
}

func wordsIn(v any, skip func(string) bool) []Slot {
	var slots []Slot
	switch n := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			f := &field{n, k}
			slots = append(append(slots, f.nameSlots()...), f.words(skip)...)
		}
	case []any:
		for i, e := range n {
			if text, ok := e.(string); ok {
				slots = append(slots, word(text, skip, func(s string) { n[i] = s })...)
			} else {
				slots = append(slots, wordsIn(e, skip)...)
			}
		}
	}
	return slots
}

func word(text string, skip func(string) bool, set func(string)) []Slot {
	if strings.TrimSpace(text) == "" || skip != nil && skip(text) {
		return nil
	}
	return []Slot{{Text: text, Set: set}}
}

// schemaTexts are the keywords of a JSON schema that the user writes the value of.
var schemaTexts = map[string]bool{
	"description": true, "title": true, "$comment": true,
	"const": true, "default": true, "enum": true, "examples": true, "example": true,
}

// schemaNames are the keywords whose fields are schemas by a name the user chose.
var schemaNames = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}

// schemaSlots are the texts of v, the format of an answer or a schema in it: what it describes and the values it
// names. What it is built with, such as a type or the name of a property, is none when it is an identifier. named is
// whether the fields of v are named by the user.
func schemaSlots(v any, named bool) []Slot {
	var slots []Slot
	switch n := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			f := &field{n, k}
			slots = append(slots, f.nameSlots()...)
			text, isText := n[k].(string)
			switch {
			case !named && schemaTexts[k]:
				if isText {
					slots = append(slots, word(text, nil, f.set)...)
				} else {
					slots = append(slots, wordsIn(n[k], nil)...)
				}
			case isText:
				slots = append(slots, word(text, isIdentifier, f.set)...)
			default:
				slots = append(slots, schemaSlots(n[k], !named && schemaNames[k])...)
			}
		}
	case []any:
		for i, e := range n {
			if text, ok := e.(string); ok {
				slots = append(slots, word(text, isIdentifier, func(s string) { n[i] = s })...)
			} else {
				slots = append(slots, schemaSlots(e, false)...)
			}
		}
	}
	return slots
}
