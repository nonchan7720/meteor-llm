// Package tokens estimates a request's input tokens as LiteLLM's router does for its tpm limits
// (litellm.token_counter with no model: cl100k_base, OpenAI's chat message overhead). The encoder
// itself is the infrastructure's.
package tokens

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// LiteLLM's counting constants.
const (
	// chunkChars is how many characters are encoded at a time (TIKTOKEN_ENCODE_CHUNK_SIZE_CHARS).
	chunkChars = 1024
	// maxExactChars is the longest text counted exactly; a longer one is extrapolated from samples
	// (TOKEN_COUNTER_MAX_EXACT_CHARS, EXTRAPOLATION_SAMPLES).
	maxExactChars = 4_000_000
	samples       = 16
	// perMessage is each message's overhead, replyPrimer the reply's (cl100k chat models).
	perMessage, perName, replyPrimer = 3, 1, 3
	// The image sizes and costs of OpenAI's high-detail tiles.
	imageBase, imageTile          = 85, 170
	imageShortSide, imageLongSide = 768, 2000
	tileSide                      = 512
)

// Counter counts tokens as LiteLLM does, with an encoder of cl100k_base.
type Counter struct {
	encode func(text string) int
	// o200k is the o200k_base tokens of a text, nil when unknown (see Estimate).
	o200k func(text string) int
	// keys is the order of an object's keys, nil for sorted.
	keys func(map[string]any) []string
}

// NewCounter is a counter over encode, the cl100k_base tokens of a text (special tokens counted as
// plain text, as LiteLLM encodes them).
func NewCounter(encode func(text string) int) *Counter { return &Counter{encode: encode} }

// errUncountable is a block LiteLLM's counter raises on: its router then estimates 0.
var errUncountable = errors.New("uncountable content")

// Input is the request's input tokens as LiteLLM's router estimates them for a tpm limit: the text
// of a Responses call's string input (nothing else of it), the messages of a Messages or Chat
// Completions call (not a Messages call's system prompt, nor the tools). A request LiteLLM cannot
// count is 0.
func (c *Counter) Input(ct hook.CallType, body map[string]any) int {
	switch ct {
	case hook.CallTypeResponses:
		if s, ok := body["input"].(string); ok {
			return c.Count(s)
		}
	case hook.CallTypeAnthropicMessages, hook.CallTypeCompletion:
		messages, ok := body["messages"].([]any)
		if !ok {
			return 0
		}
		n, err := c.countMessages(messages)
		if err != nil {
			return 0
		}
		return n + replyPrimer
	}
	return 0
}

// Count is the text's cl100k_base tokens, encoded 1024 characters at a time, extrapolated from
// evenly spaced samples beyond 4 million characters.
func (c *Counter) Count(text string) int {
	runes := []rune(text)
	if len(runes) <= maxExactChars {
		return c.countExactly(runes)
	}
	size := maxExactChars / samples
	last := len(runes) - size
	sampled, chars := 0, 0
	for i := range samples {
		start := last * i / (samples - 1)
		sampled += c.countExactly(runes[start : start+size])
		chars += size
	}
	return int(math.RoundToEven(float64(sampled) * float64(len(runes)) / float64(chars)))
}

func (c *Counter) countExactly(runes []rune) int {
	n := 0
	for start := 0; start < len(runes); start += chunkChars {
		n += c.encode(string(runes[start:min(start+chunkChars, len(runes))]))
	}
	return n
}

// countMessages is LiteLLM's _count_messages: each message's overhead and its string fields
// (a name costs one more), and the blocks of a content list.
func (c *Counter) countMessages(messages []any) (int, error) {
	n := 0
	for _, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok {
			return 0, errUncountable
		}
		n += perMessage
		for k, v := range m {
			switch x := v.(type) {
			case string:
				if k == "tool_calls" || k == "function_call" {
					return 0, errUncountable
				}
				n += c.Count(x)
				if k == "name" {
					n += perName
				}
			case map[string]any:
				switch k {
				case "function_call":
					n += c.Count(c.arguments(x))
				case "provider_specific_fields":
					n += c.compactionSummaries(x)
				}
			case []any:
				if k == "tool_calls" {
					m, err := c.countToolCalls(x)
					if err != nil {
						return 0, err
					}
					n += m
				}
				if k != "content" {
					continue
				}
				m, err := c.countContent(x)
				if err != nil {
					return 0, err
				}
				n += m
			}
		}
	}
	return n, nil
}

// toolCallError is a tool call without its function, which LiteLLM's counter fails on.
type toolCallError string

func (e toolCallError) Error() string { return string(e) }

// countToolCalls is an assistant message's tool_calls: the arguments of their functions.
func (c *Counter) countToolCalls(calls []any) (int, error) {
	n := 0
	for _, raw := range calls {
		call, _ := raw.(map[string]any)
		if _, ok := call["function"]; !ok {
			return 0, toolCallError("Unsupported tool call " + c.str(raw) + " must contain a function key")
		}
		function, ok := call["function"].(map[string]any)
		if !ok {
			return 0, errUncountable
		}
		n += c.Count(c.arguments(function))
	}
	return n, nil
}

func (c *Counter) arguments(function map[string]any) string {
	if arguments, ok := function["arguments"]; ok {
		return c.str(arguments)
	}
	return ""
}

// compactionSummaries is the summaries of the compaction_blocks of a message's provider_specific_fields.
func (c *Counter) compactionSummaries(fields map[string]any) int {
	blocks, _ := fields["compaction_blocks"].([]any)
	n := 0
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		if summary, ok := block["content"].(string); ok && block["type"] == "compaction" {
			n += c.Count(summary)
		}
	}
	return n
}

// textFields are the field holding the text of a text-like block, by its type.
var textFields = map[string]string{
	"text": "text", "thinking": "thinking", "redacted_thinking": "thinking", "compaction": "content", "fallback": "text",
}

// toolFields are the fields LiteLLM counts of a tool block, by its type: the readable fields of a
// server tool's block (_ANTHROPIC_SERVER_TOOL_FIELDS), the fields of a client tool's TypedDict.
var toolFields = map[string][]string{
	"tool_use":      {"name", "input", "caller"},
	"tool_result":   {"content"},
	"search_result": {"source", "title", "content"},

	"server_tool_use":                               {"name", "input"},
	"mcp_tool_use":                                  {"name", "input"},
	"web_search_tool_result":                        {"content"},
	"web_fetch_tool_result":                         {"content"},
	"code_execution_tool_result":                    {"content"},
	"bash_code_execution_tool_result":               {"content"},
	"text_editor_code_execution_tool_result":        {"content"},
	"mcp_tool_result":                               {"content"},
	"web_search_result":                             {"url", "title", "snippet"},
	"web_fetch_result":                              {"url", "content"},
	"code_execution_result":                         {"stdout", "stderr", "content"},
	"bash_code_execution_result":                    {"stdout", "stderr", "content"},
	"text_editor_code_execution_view_result":        {"content"},
	"text_editor_code_execution_str_replace_result": {"lines"},
	"text_editor_code_execution_create_result":      {},
	"encrypted_code_execution_result":               {"stderr", "content"},
	"code_execution_output":                         {},
	"bash_code_execution_output":                    {},
	"web_search_tool_result_error":                  {"error_code"},
	"web_fetch_tool_result_error":                   {"error_code"},
	"code_execution_tool_result_error":              {"error_code"},
	"bash_code_execution_tool_result_error":         {"error_code"},
	"text_editor_code_execution_tool_result_error":  {"error_code", "error_message"},
}

// serverTool is a block of a server tool, whose content may be a block itself.
func serverTool(typ string) bool {
	switch typ {
	case "tool_use", "tool_result", "search_result":
		return false
	}
	_, ok := toolFields[typ]
	return ok
}

// countContent is LiteLLM's _count_content_list: the text of text-like blocks, images by size,
// documents and files, the fields of tool blocks and tool changes; any other block cannot be
// counted. A mapping is iterated as Python iterates it: by its keys.
func (c *Counter) countContent(content any) (int, error) {
	var blocks []any
	switch v := content.(type) {
	case []any:
		blocks = v
	case map[string]any:
		for k := range v {
			blocks = append(blocks, k)
		}
	default:
		return 0, errUncountable
	}
	n := 0
	for _, raw := range blocks {
		if s, ok := raw.(string); ok {
			n += c.Count(s)
			continue
		}
		b, ok := raw.(map[string]any)
		if !ok {
			return 0, notSubscriptable(raw)
		}
		if _, ok := b["type"]; !ok {
			return 0, errNoType
		}
		typ, _ := b["type"].(string)
		var m int
		var err error
		switch field, text := textFields[typ]; {
		case text:
			if truthy(b[field]) {
				m = c.Count(c.str(b[field]))
			}
		case typ == "image_url":
			m, err = imageURL(b["image_url"])
		case typ == "image":
			source, ok := b["source"]
			if !ok {
				return 0, errNoSource
			}
			m, err = imageSource(source)
		case typ == "document":
			m, err = c.countDocument(b)
		case typ == "file":
			m = c.countFile(b["file"])
		case typ == "tool_reference":
			if truthy(b["tool_name"]) {
				m = c.Count(c.str(b["tool_name"]))
			}
		case typ == "tool_addition" || typ == "tool_removal":
			m, err = c.toolChange(b["tool"])
		default:
			if _, ok := toolFields[typ]; !ok {
				return 0, unsupported("The token counter can't count content blocks of type %s", c.str(b["type"]))
			}
			m, err = c.countBlock(b, 0)
		}
		if err != nil {
			return 0, err
		}
		n += m
	}
	return n, nil
}

// errNoType and errNoSource are Python's KeyError of a block without a type and an image without a source.
var (
	errNoType   = errors.New("'type'")
	errNoSource = errors.New("'source'")
)

// notSubscriptable is Python's TypeError of a content block that is neither a text nor an object.
func notSubscriptable(v any) error {
	switch v.(type) {
	case nil:
		return errors.New("'NoneType' object is not subscriptable")
	case bool:
		return errors.New("'bool' object is not subscriptable")
	case []any:
		return errors.New("list indices must be integers or slices, not str")
	}
	if strings.ContainsAny(pytext.Number(v), ".e") {
		return errors.New("'float' object is not subscriptable")
	}
	return errors.New("'int' object is not subscriptable")
}

// maxBlockDepth is how deeply server tool blocks may nest in each other's content
// (DEFAULT_MAX_RECURSE_DEPTH).
const maxBlockDepth = 100

// countBlock is LiteLLM's _count_anthropic_content: the fields of a tool block, or a document
// that is one's content. depth is how deeply the block is nested in server tool content.
func (c *Counter) countBlock(b map[string]any, depth int) (int, error) {
	if depth >= maxBlockDepth {
		return 0, unsupported("Anthropic tool content nesting exceeds the token counter limit")
	}
	typ, _ := b["type"].(string)
	if typ == "document" {
		if !validDocument(b) {
			return 0, errUncountable
		}
		return c.countDocument(b)
	}
	fields, ok := toolFields[typ]
	if !ok {
		return 0, fmt.Errorf("Unknown Anthropic content type: '%s'", c.str(b["type"])) //nolint:staticcheck // LiteLLM's message
	}
	n := 0
	for _, f := range fields {
		switch v := b[f].(type) {
		case string:
			n += c.Count(v)
		case []any:
			m, err := c.countContent(v)
			if err != nil {
				return 0, fieldError(typ, f, err)
			}
			n += m
		case map[string]any:
			// a server tool's content block is counted as a block, any other mapping (a tool's
			// input) as Python prints it
			if f == "content" && serverTool(typ) {
				m, err := c.countBlock(v, depth+1)
				if err != nil {
					return 0, fieldError(typ, f, err)
				}
				n += m
				continue
			}
			n += c.Count(c.str(v))
		}
	}
	return n, nil
}

// fieldError is a field of a tool block that cannot be counted: a server tool's block is refused, a client tool's
// fails.
func fieldError(typ, field string, err error) error {
	if _, ok := errors.AsType[*UnsupportedError](err); ok {
		return err
	}
	if serverTool(typ) {
		return unsupported("The token counter can't read the %s field of a %s block: %s", field, typ, err)
	}
	return fmt.Errorf("Error counting field '%s': %w", field, err) //nolint:staticcheck // LiteLLM's message
}

// countDocument is a document block: its title and context, then its source: a text, content
// blocks, or anything else priced as an image would be. A PDF is therefore the base cost of an
// image, which LiteLLM falls back to only when it cannot read the PDF's pages.
func (c *Counter) countDocument(b map[string]any) (int, error) {
	src, ok := b["source"].(map[string]any)
	if !ok {
		return 0, errUncountable
	}
	n := 0
	for _, f := range []string{"title", "context"} {
		if truthy(b[f]) {
			m, err := c.countValue(b[f])
			if err != nil {
				return 0, err
			}
			n += m
		}
	}
	var m int
	var err error
	switch src["type"] {
	case "text":
		data, ok := src["data"]
		if !ok {
			return 0, errUncountable
		}
		m, err = c.countValue(data)
	case "content":
		if s, ok := src["content"].(string); ok {
			m = c.Count(s)
		} else {
			m, err = c.countContent(src["content"])
		}
	default:
		m, err = imageSource(src)
	}
	return n + m, err
}

// countFile is a chat completions file block, which LiteLLM prices as a document: its file name and
// its inline data.
func (c *Counter) countFile(v any) int {
	file, _ := v.(map[string]any)
	n := 0
	if name, _ := file["filename"].(string); name != "" {
		n = c.Count(name)
	}
	if data, _ := file["file_data"].(string); data != "" {
		n += inlineImageTokens(data)
	}
	return n
}

// countValue is LiteLLM's count of a value that should be a text: an empty list or mapping has no
// tokens, anything else but a text cannot be counted.
func (c *Counter) countValue(v any) (int, error) {
	switch v := v.(type) {
	case string:
		return c.Count(v), nil
	case []any:
		if len(v) == 0 {
			return 0, nil
		}
	case map[string]any:
		if len(v) == 0 {
			return 0, nil
		}
	}
	return 0, errUncountable
}

// toolChange is a tool_addition's or tool_removal's tool: the names it refers to, or its definition as
// a request's tools are counted.
func (c *Counter) toolChange(v any) (int, error) {
	tool, _ := v.(map[string]any)
	name, _ := tool["name"].(string)
	server, _ := tool["server_name"].(string)
	_, hasName := tool["name"].(string)
	_, hasServer := tool["server_name"].(string)
	switch tool["type"] {
	case "tool_definition":
		if definition, ok := tool["definition"].(map[string]any); ok {
			return c.Count(c.functionDefinitions([]any{definition})), nil
		}
	case "tool_reference":
		if hasName {
			return c.Count(name), nil
		}
	case "mcp_tool_reference":
		if hasName && hasServer {
			return c.Count(server) + c.Count(name), nil
		}
	case "mcp_toolset_reference":
		if hasServer {
			return c.Count(server), nil
		}
	}
	return 0, unsupported("The token counter can't count tool changes whose target type is %s", c.str(tool["type"]))
}

// ImageTokens is the cost of a width x height image in OpenAI's high-detail tiles, as LiteLLM
// estimates any inline image: scaled to 768 pixels on its short side (when either side is longer)
// and at most 2000 on its long one, 85 plus 170 for each 512-pixel tile.
func ImageTokens(width, height int) int {
	w, h := width, height
	if w > imageShortSide || h > imageShortSide {
		aspect := float64(max(w, h)) / float64(min(w, h))
		if w <= h {
			w, h = imageShortSide, int(imageShortSide*aspect)
			if h > imageLongSide {
				h, w = imageLongSide, int(imageLongSide/aspect)
			}
		} else {
			h, w = imageShortSide, int(imageShortSide*aspect)
			if w > imageLongSide {
				w, h = imageLongSide, int(imageLongSide/aspect)
			}
		}
	}
	tiles := ((w + tileSide - 1) / tileSide) * ((h + tileSide - 1) / tileSide)
	return imageBase + imageTile*tiles
}

// ResponsesPrompt is the prompt of a Responses request as LiteLLM estimates the usage of a stream
// cut short: its instructions and input as chat messages (a system message, a message per input
// message, a tool message per tool output), counted as messages are, with the reply's overhead.
// A request it cannot count is 0.
func (c *Counter) ResponsesPrompt(body map[string]any) int {
	var messages []any
	if s, ok := body["instructions"].(string); ok && s != "" {
		messages = append(messages, map[string]any{"role": "system", "content": s})
	}
	switch input := body["input"].(type) {
	case string:
		messages = append(messages, map[string]any{"role": "user", "content": input})
	case []any:
		for _, raw := range input {
			if m := chatMessage(raw); m != nil {
				messages = append(messages, m)
			}
		}
	}
	return c.ChatPrompt(messages)
}

// ChatPrompt is the prompt of chat messages as LiteLLM's chat stream estimates the usage of a stream
// that failed: the messages, each with its overhead, and the reply's. Messages it cannot count are 0.
func (c *Counter) ChatPrompt(messages []any) int {
	n, err := c.countMessages(messages)
	if err != nil {
		return 0
	}
	return n + replyPrimer
}

// chatMessage is a Responses input item as a chat message, nil for an item with no text to count.
func chatMessage(raw any) map[string]any {
	item, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if item["type"] == "function_call_output" {
		m := map[string]any{"role": "tool", "tool_call_id": item["call_id"]}
		if s, ok := item["output"].(string); ok {
			m["content"] = s
		}
		return m
	}
	role, ok := item["role"].(string)
	if !ok {
		return nil
	}
	m := map[string]any{"role": role}
	switch content := item["content"].(type) {
	case string:
		m["content"] = content
	case []any:
		var blocks []any
		for _, p := range content {
			part, _ := p.(map[string]any)
			if text, ok := part["text"].(string); ok {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
		}
		m["content"] = blocks
	}
	return m
}
