package tokens

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The local estimate of a Messages request (LiteLLM's proxy counts it with litellm.token_counter when no
// provider does): its messages, system prompt and tools, with the encoding of the model it names.

// ErrOtherCount is a request LiteLLM counts with what this package does not have: another tokenizer than
// OpenAI's (Claude's, DeepSeek's, Llama's), tokens a model's row of the cost map or its chat template add, or the
// pages of a PDF.
var ErrOtherCount = errors.New("counted with another tokenizer")

// UnsupportedError is a content block the counter reads nothing of (UnsupportedContentTypeError).
type UnsupportedError struct{ Message string }

func (e *UnsupportedError) Error() string { return e.Message }

func unsupported(format string, args ...any) error {
	return &UnsupportedError{Message: fmt.Sprintf(format, args...)}
}

// WithO200k makes encode, the o200k_base tokens of a text, count the requests of OpenAI's newer models.
func (c *Counter) WithO200k(encode func(text string) int) *Counter {
	out := *c
	out.o200k = encode
	return &out
}

// Request is a Messages request to estimate, its values as DecodeOrdered decodes them.
type Request struct {
	Model    string
	Messages []any
	// System is the system prompt, counted as a system message when it is a text or a list that is not empty.
	System     any
	Tools      []any
	ToolChoice any
	// Keys are an object's keys in the order they were sent.
	Keys func(map[string]any) []string
}

// Estimate is the request's input tokens. It fails with ErrOtherCount for a request LiteLLM counts otherwise,
// with an UnsupportedError for a block it refuses, and with any other error for one its counter fails on.
func (c *Counter) Estimate(r Request) (int, error) {
	encoding := encodingOf(r.Model)
	if encoding == otherEncoding || len(r.Tools) > 0 && toolTemplate.MatchString(r.Model) || readsMedia(r.Messages) || readsMedia(r.System) {
		return 0, ErrOtherCount
	}
	counter := *c
	counter.keys = r.Keys
	if encoding == o200k {
		if c.o200k == nil {
			return 0, ErrOtherCount
		}
		counter.encode = c.o200k
	}
	messages := make([]any, 0, len(r.Messages)+1)
	switch r.System.(type) {
	case string, []any:
		if truthy(r.System) {
			messages = append(messages, map[string]any{"role": "system", "content": r.System})
		}
	}
	messages = append(messages, r.Messages...)
	n, err := counter.countMessages(messages)
	if err != nil {
		if _, ok := errors.AsType[*UnsupportedError](err); ok {
			return 0, err
		}
		if _, ok := errors.AsType[toolCallError](err); ok {
			return 0, err
		}
		return 0, fmt.Errorf("Error getting number of tokens from content list: %w, default_token_count=None", err) //nolint:staticcheck // LiteLLM's message
	}
	n += replyPrimer
	if len(r.Tools) == 0 {
		return n, nil
	}
	n += counter.Count(counter.functionDefinitions(r.Tools)) + toolsOverhead
	for _, m := range messages {
		if message, _ := m.(map[string]any); message["role"] == "system" {
			n -= toolsAfterSystem
			break
		}
	}
	if !strings.Contains(strings.ToLower(r.Model), "gemini") {
		n += counter.toolChoice(r.ToolChoice)
	}
	return n, nil
}

// The tokens tools add, less when there is a system message, and those of a tool choice
// (OPENAI_TOOL_CHOICE_TOKENS).
const (
	toolsOverhead, toolsAfterSystem = 9, 4
	toolChoiceNone, toolChoiceNamed = 1, 7
)

// toolChoice is _count_tool_choice.
func (c *Counter) toolChoice(choice any) int {
	m, _ := choice.(map[string]any)
	if choice == "none" || m["type"] == "none" {
		return toolChoiceNone
	}
	if m["type"] == "any" {
		return 0
	}
	function, _ := m["function"].(map[string]any)
	for _, named := range []map[string]any{function, m} {
		if name, ok := named["name"].(string); ok {
			return toolChoiceNamed + c.Count(name)
		}
	}
	return 0
}

type encoding int

const (
	cl100k encoding = iota
	o200k
	otherEncoding
)

var (
	// otherTokenizer are the names LiteLLM counts with a tokenizer of Hugging Face (huggingface_tokenizer_kind),
	// but for the Claude models it names one by one (claudeTokenizer).
	otherTokenizer = regexp.MustCompile(`(?i)deepseek[-_.](?:chat[-_.])?v[34]|(?:^|/)deepseek-(?:chat|reasoner|flash)(?::free)?$|llama-[23]|replicate|^command-r`)
	// claudeTokenizer are the names of its Anthropic rows after Claude 3.
	claudeTokenizer = regexp.MustCompile(`^claude-(?:haiku-4-5(?:-20251001)?|sonnet-4-5(?:-20250929)?|opus-4-5(?:-20251101)?|opus-4-6(?:-20260205)?|` +
		`opus-4-7(?:-20260416)?|opus-4-8|sonnet-4-6|(?:sonnet|opus)-5(?:-5)?|(?:fable|mythos)-5(?:-[12])?|mythos-preview|haiku-5-5|(?:haiku|sonnet|opus|fable)-latest)$`)
	// framed are the models whose row of the cost map adds tokens to a count (token_count_framing and the like).
	framed = regexp.MustCompile(`(?i)moonshotai\.kimi-k3|^(?:bedrock|databricks)/.*kimi-(?:k3|latest)|^deepseek/deepseek-(?:flash|pro)-latest|` +
		`^(?:azure_ai|bedrock_mantle|kyma|(?:perplexity/|vertex_ai/)?xai)/.*grok-4[-.](?:1-fast|3)`)
	// toolTemplate are the models whose chat template renders the tools (chat_template_tool_section).
	toolTemplate = regexp.MustCompile(`(?i)qwen3[._]?5(?:\D|$)|grok-4[-.][13](?:[^.\d]|$)`)
	// gpt35 are Azure's names of gpt-3.5, which the pattern below would take for a later release.
	gpt35 = regexp.MustCompile(`(?:^|/)gpt-35-turbo(?:-[^/]*)?$`)
	// o200kNames are the names OpenAI's models since gpt-4o have.
	o200kNames = regexp.MustCompile(`(?:^|/)(?:(?:o1|o3|o4-mini|gpt-4\.1|gpt-4o)(?:$|-)|gpt-5|gpt-4\.5-|chatgpt-4o-|ft:gpt-4o|(?:gpt-(?:[5-9]|[1-9]\d+)|o[1-9]\d*)(?:[.-]|$))[^/]*$`)
	// o200kRows are the rows of OpenAI's and Azure's models of the cost map with other names.
	o200kRows = regexp.MustCompile(`^(?:azure/(?:(?:eu|us)/)?)?(?:codex-mini|computer-use-preview(?:-2025-03-11)?|gpt-audio(?:-1\.5|-mini)?(?:-20\d\d-\d\d-\d\d)?|` +
		`(?:gpt-)?(?:chat|astra|luna|terra|sol|mini|daybreak-red|daybreak-blue)-latest|gpt-rosalind-(?:research|discovery)|ft:gpt-4\.1(?:-mini|-nano)?-2025-04-14)$|^openai/container$`)
)

// encodingOf is the tokenizer a count of the model takes: select_tokenizer and openai_tokenizer_encoding_name.
func encodingOf(model string) encoding {
	switch {
	case otherTokenizer.MatchString(model), claudeTokenizer.MatchString(model), framed.MatchString(model):
		return otherEncoding
	case gpt35.MatchString(model):
		return cl100k
	case o200kNames.MatchString(model):
		return o200k
	}
	// a name is also looked up without what comes before each of its slashes
	for name, more := model, true; more; _, name, more = strings.Cut(name, "/") {
		if o200kRows.MatchString(name) {
			return o200k
		}
	}
	return cl100k
}

// readsMedia is whether counting v reads what this package does not: the pages of an inline PDF, or an image
// that is downloaded for its size (detail high).
func readsMedia(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, readsMedia)
	case map[string]any:
		if u, _ := v["url"].(string); v["detail"] == "high" && strings.HasPrefix(u, "http") {
			return true
		}
		for _, k := range []string{"media_type", "file_data", "url", "data"} {
			if s, _ := v[k].(string); strings.Contains(strings.ToLower(s[:min(len(s), len("data:application/x-pdf"))]), "application/pdf") {
				return true
			}
		}
		for _, k := range []string{"content", "source", "image_url", "file"} {
			if readsMedia(v[k]) {
				return true
			}
		}
	}
	return false
}

// DecodeOrdered decodes a JSON object as encoding/json does with numbers kept as written, along with the order
// of the keys of each object in it: LiteLLM counts a tool's input and parameters as Python prints them, in the
// order they were sent.
func DecodeOrdered(data []byte) (body map[string]any, keys func(map[string]any) []string, err error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	order := map[uintptr]ordered{}
	v, err := decodeOrdered(dec, order)
	if err != nil {
		return nil, nil, err
	}
	body, ok := v.(map[string]any)
	if !ok {
		return nil, nil, errors.New("not a JSON object")
	}
	return body, func(m map[string]any) []string {
		if known, ok := order[reflect.ValueOf(m).Pointer()]; ok && len(known.keys) == len(m) {
			return known.keys
		}
		return jsonvalue.SortedKeys(m)
	}, nil
}

// ordered is an object with the order of its keys: it is known by its address, so it is kept alive.
type ordered struct {
	object map[string]any
	keys   []string
}

func decodeOrdered(dec *json.Decoder, order map[uintptr]ordered) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('['):
		list := []any{}
		for dec.More() {
			v, err := decodeOrdered(dec, order)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err = dec.Token()
		return list, err
	case json.Delim('{'):
		m := map[string]any{}
		var keys []string
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeOrdered(dec, order)
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			if _, twice := m[key]; !twice {
				keys = append(keys, key)
			}
			m[key] = v
		}
		order[reflect.ValueOf(m).Pointer()] = ordered{m, keys}
		_, err = dec.Token()
		return m, err
	}
	return t, nil
}

// functionDefinitions is _format_function_definitions: the tools as the TypeScript namespace OpenAI's models are
// prompted with.
func (c *Counter) functionDefinitions(tools []any) string {
	lines := []string{"namespace functions {", ""}
	for _, t := range tools {
		tool, ok := t.(map[string]any)
		if !ok {
			continue
		}
		lines = append(lines, c.toolDefinitions(tool)...)
	}
	return strings.Join(append(lines, "} // namespace functions"), "\n")
}

// mappedToolKeys are the keys of an Anthropic tool that are no parameter of its (_ANTHROPIC_TOOL_KEYS_MAPPED_BY_BRIDGE).
var mappedToolKeys = map[string]bool{
	"name": true, "input_schema": true, "description": true, "cache_control": true, "strict": true, "type": true,
	"eager_input_streaming": true, "custom": true, "defer_loading": true,
}

// toolDefinitions is the lines of the functions of a tool: OpenAI's function, Gemini's declarations, or an
// Anthropic tool.
func (c *Counter) toolDefinitions(tool map[string]any) []string {
	if function, ok := tool["function"].(map[string]any); ok {
		return c.function(function["name"], function["description"], functionParameters(function))
	}
	declarations := tool["function_declarations"]
	if !truthy(declarations) {
		declarations = tool["functionDeclarations"]
	}
	if list, ok := declarations.([]any); ok {
		var out []string
		for _, d := range list {
			if declaration, ok := d.(map[string]any); ok {
				out = append(out, c.function(declaration["name"], declaration["description"], functionParameters(declaration))...)
			}
		}
		return out
	}
	schema := tool["input_schema"]
	if !truthy(schema) {
		schema = tool["parameters"]
	}
	declared, _ := schema.(map[string]any)
	parameters := map[string]any{}
	for _, k := range []string{"properties", "required"} {
		if v, ok := declared[k]; ok {
			parameters[k] = v
		}
		if v, ok := tool[k]; ok && tool["input_schema"] != nil && !mappedToolKeys[k] {
			parameters[k] = v
		}
	}
	return c.function(tool["name"], tool["description"], parameters)
}

func functionParameters(function map[string]any) map[string]any {
	for _, k := range []string{"parameters", "parametersJsonSchema"} {
		if truthy(function[k]) {
			parameters, _ := function[k].(map[string]any)
			return parameters
		}
	}
	return nil
}

// function is _format_single_function_definition.
func (c *Counter) function(name, description any, parameters map[string]any) []string {
	if !truthy(name) {
		return nil
	}
	var out []string
	if truthy(description) {
		out = append(out, "// "+c.str(description))
	}
	if properties, _ := parameters["properties"].(map[string]any); len(properties) == 0 {
		return append(out, "type "+c.str(name)+" = () => any;", "")
	}
	return append(out, "type "+c.str(name)+" = (_: {", c.objectParameters(parameters, 0), "}) => any;", "")
}

// objectParameters is _format_object_parameters.
func (c *Counter) objectParameters(parameters map[string]any, indent int) string {
	properties, _ := parameters["properties"].(map[string]any)
	if len(properties) == 0 {
		return ""
	}
	required := map[string]bool{}
	list, _ := parameters["required"].([]any)
	for _, k := range list {
		if name, ok := k.(string); ok {
			required[name] = true
		}
	}
	pad := strings.Repeat(" ", indent)
	var lines []string
	for _, k := range c.order(properties) {
		property, _ := properties[k].(map[string]any)
		if truthy(property["description"]) {
			lines = append(lines, pad+"// "+c.str(property["description"]))
		}
		question := "?"
		if required[k] {
			question = ""
		}
		lines = append(lines, pad+k+question+": "+c.typeOf(properties[k], indent)+",")
	}
	return strings.Join(lines, "\n")
}

// typeOf is _format_type.
func (c *Counter) typeOf(property any, indent int) string {
	p, _ := property.(map[string]any)
	enum, isEnum := p["enum"].([]any)
	typ, _ := p["type"].(string)
	switch typ {
	case "string", "integer", "number":
		if isEnum {
			items := make([]string, len(enum))
			for i, item := range enum {
				items[i] = `"` + c.str(item) + `"`
			}
			return strings.Join(items, " | ")
		}
		if typ == "string" {
			return typ
		}
		return "number"
	case "array":
		return c.typeOf(p["items"], indent) + "[]"
	case "object":
		return "{\n" + c.objectParameters(p, indent+2) + "\n}"
	case "boolean", "null":
		return typ
	}
	return "any"
}

func (c *Counter) order(m map[string]any) []string {
	if c.keys == nil {
		return jsonvalue.SortedKeys(m)
	}
	return c.keys(m)
}

// str is Python's str() of a value, an object's keys in the order they were sent when that is known.
func (c *Counter) str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return c.repr(v)
}

func (c *Counter) repr(v any) string {
	switch v := v.(type) {
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = c.repr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		parts := make([]string, 0, len(v))
		for _, k := range c.order(v) {
			parts = append(parts, pytext.StrRepr(k)+": "+c.repr(v[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return pytext.Repr(v)
}
