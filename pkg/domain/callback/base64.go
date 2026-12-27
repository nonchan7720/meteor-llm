package callback

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	// maxLoggedBase64 is how much base64 a log holds as it is (LiteLLM's MAX_BASE64_LENGTH_FOR_LOGGING).
	maxLoggedBase64 = 64
	// maxBase64Depth is how deep in the messages base64 is looked for.
	maxBase64Depth = 20
)

var dataURI = regexp.MustCompile(`data:([^;,\s]{1,255});base64,([A-Za-z0-9+/=]+)`)

// shortened is a copy of v, the messages of a call, as LiteLLM logs them (truncate_base64_in_messages):
// the base64 of a data URI in any text, and the data of an Anthropic base64 source, is replaced by its
// size when it is long.
func shortened(v any) any { return shortenedAt(v, 0) }

func shortenedAt(v any, depth int) any {
	if s, ok := v.(string); ok {
		return shortURIs(s)
	}
	if depth > maxBase64Depth {
		return v
	}
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			if s, ok := child.(string); ok && k == "data" && n["type"] == "base64" {
				if len(s) > maxLoggedBase64 {
					s = "[base64_data truncated: " + base64Size(len(s)) + "]"
				}
				out[k] = s
				continue
			}
			out[k] = shortenedAt(child, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = shortenedAt(child, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = shortenedAt(child, depth+1)
		}
		return out
	}
	return v
}

func shortURIs(s string) string {
	if !strings.Contains(s, ";base64,") {
		return s
	}
	return dataURI.ReplaceAllStringFunc(s, func(uri string) string {
		head, data, _ := strings.Cut(uri, ";base64,")
		if len(data) <= maxLoggedBase64 {
			return uri
		}
		return head + ";base64,[base64_data truncated: " + base64Size(len(data)) + "]"
	})
}

// base64Size is about how many bytes n characters of base64 hold.
func base64Size(n int) string {
	switch size := float64(n) * 3 / 4; {
	case size >= 1<<20:
		return fmt.Sprintf("%.2fMB", size/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.1fKB", size/(1<<10))
	default:
		return fmt.Sprintf("%dB", int(size))
	}
}
