package tokens

import (
	"encoding/json"
	"strings"
)

// validDocument is whether a document that is a server tool block's content passes LiteLLM's check
// of it against the Messages API's document parameter (AnthropicMessagesDocumentParam, validated
// by pydantic in lax mode): a source of a known shape, a text title and context, a mapping for
// cache control, citations that are null or say whether they are enabled. A document that fails
// it cannot be counted. Other keys are allowed.
func validDocument(b map[string]any) bool {
	for _, f := range []string{"title", "context"} {
		if v, ok := b[f]; ok {
			if _, text := v.(string); !text {
				return false
			}
		}
	}
	if !validCacheControl(b) {
		return false
	}
	if v, ok := b["citations"]; ok && v != nil {
		c, _ := v.(map[string]any)
		if _, ok := laxBool(c["enabled"]); !ok {
			return false
		}
	}
	src, _ := b["source"].(map[string]any)
	switch src["type"] {
	case "text":
		return src["media_type"] == "text/plain" && isText(src["data"])
	case "content":
		if isText(src["content"]) {
			return true
		}
		blocks, ok := src["content"].([]any)
		if !ok {
			return false
		}
		for _, raw := range blocks {
			block, _ := raw.(map[string]any)
			if !validCacheControl(block) {
				return false
			}
			switch block["type"] {
			case "text":
				if !isText(block["text"]) {
					return false
				}
			case "image":
				s, _ := block["source"].(map[string]any)
				if !validSource(s) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	return validSource(src)
}

// validSource is a base64, URL or file source with its fields.
func validSource(src map[string]any) bool {
	switch src["type"] {
	case "base64":
		return isText(src["media_type"]) && isText(src["data"])
	case "url":
		return isText(src["url"])
	case "file":
		return isText(src["file_id"])
	}
	return false
}

// validCacheControl is a block's cache control: absent, null or a mapping.
func validCacheControl(b map[string]any) bool {
	v, ok := b["cache_control"]
	if !ok || v == nil {
		return true
	}
	_, ok = v.(map[string]any)
	return ok
}

func isText(v any) bool {
	_, ok := v.(string)
	return ok
}

// laxBool is pydantic's lax bool: a bool, 0 or 1, or one of the words it reads as one.
func laxBool(v any) (value, ok bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case json.Number:
		f, err := v.Float64()
		if err == nil && (f == 0 || f == 1) {
			return f == 1, true
		}
	case float64:
		if v == 0 || v == 1 {
			return v == 1, true
		}
	case string:
		switch strings.ToLower(v) {
		case "0", "off", "f", "false", "n", "no":
			return false, true
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		}
	}
	return false, false
}
