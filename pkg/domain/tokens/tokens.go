// Package tokens estimates a request's input tokens as LiteLLM's router does for its tpm limits
// (litellm.token_counter with no model: cl100k_base, OpenAI's chat message overhead). The encoder
// itself is the infrastructure's.
package tokens

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"  // image sizes LiteLLM reads
	_ "image/jpeg" // image sizes LiteLLM reads
	_ "image/png"  // image sizes LiteLLM reads
	"math"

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
}

// NewCounter is a counter over encode, the cl100k_base tokens of a text (special tokens counted as
// plain text, as LiteLLM encodes them).
func NewCounter(encode func(text string) int) *Counter { return &Counter{encode: encode} }

// errUncountable is a block LiteLLM's counter raises on: its router then estimates 0.
var errUncountable = errors.New("uncountable content")

// Input is the request's input tokens as LiteLLM's router estimates them for a tpm limit: the text
// of a Responses call's string input (nothing else of it), the messages of a Messages call (not
// its system prompt or tools). A request LiteLLM cannot count is 0.
func (c *Counter) Input(ct hook.CallType, body map[string]any) int {
	switch ct {
	case hook.CallTypeResponses:
		if s, ok := body["input"].(string); ok {
			return c.Count(s)
		}
	case hook.CallTypeAnthropicMessages:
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
				n += c.Count(x)
				if k == "name" {
					n += perName
				}
			case []any:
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

// textFields are the field holding the text of a text-like block, by its type.
var textFields = map[string]string{
	"text": "text", "thinking": "thinking", "redacted_thinking": "thinking", "compaction": "content", "fallback": "text",
}

// toolFields are the fields LiteLLM counts of a tool block, by its type (the fields of its
// TypedDict, or of a server tool's readable fields).
var toolFields = map[string][]string{
	"tool_use":                     {"name", "input"},
	"tool_result":                  {"content"},
	"search_result":                {"source", "title", "content"},
	"server_tool_use":              {"name", "input"},
	"mcp_tool_use":                 {"name", "input"},
	"web_search_tool_result":       {"content"},
	"web_fetch_tool_result":        {"content"},
	"code_execution_tool_result":   {"content"},
	"mcp_tool_result":              {"content"},
	"web_search_result":            {"url", "title", "snippet"},
	"web_fetch_result":             {"url", "content"},
	"code_execution_result":        {"stdout", "stderr", "content"},
	"web_search_tool_result_error": {"error_code"},
}

// countContent is LiteLLM's _count_content_list: the text of text-like blocks, images by size,
// the fields of tool blocks; any other block cannot be counted.
func (c *Counter) countContent(blocks []any) (int, error) {
	n := 0
	for _, raw := range blocks {
		if s, ok := raw.(string); ok {
			n += c.Count(s)
			continue
		}
		b, ok := raw.(map[string]any)
		if !ok {
			return 0, errUncountable
		}
		typ, _ := b["type"].(string)
		if field, ok := textFields[typ]; ok {
			if s := pytext.Str(b[field]); b[field] != nil && s != "" {
				n += c.Count(s)
			}
			continue
		}
		if fields, ok := toolFields[typ]; ok {
			m, err := c.countFields(b, fields)
			if err != nil {
				return 0, err
			}
			n += m
			continue
		}
		switch typ {
		case "image":
			n += imageSource(b["source"])
		case "tool_reference":
			if name, _ := b["tool_name"].(string); name != "" {
				n += c.Count(name)
			}
		default:
			return 0, errUncountable
		}
	}
	return n, nil
}

// countFields counts the fields of a tool block: a string as text, a list as content, a mapping
// (a tool's input) as Python prints it.
func (c *Counter) countFields(b map[string]any, fields []string) (int, error) {
	n := 0
	for _, f := range fields {
		switch v := b[f].(type) {
		case nil:
		case string:
			n += c.Count(v)
		case []any:
			m, err := c.countContent(v)
			if err != nil {
				return 0, err
			}
			n += m
		default:
			n += c.Count(pytext.Str(v))
		}
	}
	return n, nil
}

// imageSource is the tokens of an image block's source: an inline image by its size, any other
// (a URL, which LiteLLM does not fetch, or an image it cannot read) the base cost.
func imageSource(v any) int {
	src, _ := v.(map[string]any)
	if src["type"] != "base64" {
		return imageBase
	}
	data, _ := src["data"].(string)
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return imageBase
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return imageBase
	}
	return ImageTokens(cfg.Width, cfg.Height)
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
