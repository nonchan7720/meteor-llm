package apiformat

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The content of a request's messages: a string, a content block, or a list of either. A guardrail reads
// every string of it that reaches the model, whatever holds it, which is wider than LiteLLM; two kinds are left
// out: what a model thought, and the calls of tools.

// contentSlots are the texts of m[key], and its images. Content that holds no text a block has one in is
// read as its JSON.
func contentSlots(m map[string]any, key string) ([]Slot, []string) {
	if s, ok := fieldSlot(m, key); ok {
		return []Slot{s}, nil
	}
	var slots []Slot
	var images []string
	blocks := blocksOf(m[key])
	for i, b := range blocks {
		if text, ok := b.(string); ok {
			slots = append(slots, elementSlot(blocks, i, text))
			continue
		}
		if block, ok := asMap(b); ok {
			texts, pictures := blockSlots(block)
			slots, images = append(slots, texts...), append(images, pictures...)
		}
	}
	if one, ok := asMap(m[key]); ok && len(slots) == 0 && len(one) > 0 && !unread(one) {
		slots = []Slot{{Text: pytext.Dumps(one), Set: func(v string) { m[key] = v }}}
	}
	return slots, images
}

// blockSlots are the texts of a content block of any API, and its images. A document's are no slots: a
// guardrail gets them with the attachments (see RequestAttachments).
func blockSlots(block map[string]any) ([]Slot, []string) {
	t, _ := block["type"].(string)
	switch {
	case t == "tool_result" || t == "mcp_tool_result":
		slots, images := contentSlots(block, "content")
		return ofPart(partToolResult, slots), images
	case strings.HasSuffix(t, "_tool_result"):
		// what a tool the provider ran found: a web search, a fetched page, the output of a command
		return ofPart(partToolResult, append(nonEmpty(block, "text"), stringSlots(block["content"])...)), nil
	}
	var slots []Slot
	var images []string
	// a text is read whatever the block's type, as LiteLLM reads it
	if s, ok := fieldSlot(block, "text"); ok {
		slots = append(slots, s)
	}
	if unread(block) {
		return slots, blockImages(block)
	}
	switch t {
	case "refusal":
		if s, ok := fieldSlot(block, "refusal"); ok {
			slots = append(slots, s)
		}
	case "tool_reference":
		slots = append(slots, nonEmpty(block, "tool_name")...)
	case "search_result":
		slots = append(append(slots, nonEmpty(block, "title")...), nonEmpty(block, "source")...)
	}
	if block["content"] != nil {
		var texts []Slot
		texts, images = contentSlots(block, "content")
		slots = append(slots, texts...)
	}
	return slots, images
}

// unread is whether block is one whose other fields are no text to read here: an attachment, or what a
// model thought.
func unread(block map[string]any) bool {
	t, _ := block["type"].(string)
	switch t {
	case "image", "image_url", "input_image", "computer_screenshot", "thinking", "redacted_thinking":
		return true
	}
	return unreadableParts[t]
}

// blockImages is the image of block, a URL or a data URL.
func blockImages(block map[string]any) []string {
	url := ""
	switch block["type"] {
	case "image":
		url = imageURL(block)
	case "image_url":
		url = chatImageURL(block)
	}
	if url == "" {
		return nil
	}
	return []string{url}
}

// blocksOf is v as a list of content blocks: the list it is, or the one block.
func blocksOf(v any) []any {
	if one, ok := asMap(v); ok {
		return []any{one}
	}
	return asList(v)
}

func elementSlot(list []any, i int, text string) Slot {
	return Slot{Text: text, Set: func(v string) { list[i] = v }}
}

// noText are the fields of a tool's output that are no text of it: ids, kinds, states and encrypted copies.
var noText = map[string]bool{
	"type": true, "id": true, "tool_use_id": true, "call_id": true, "file_id": true, "container_id": true, "status": true,
	"encrypted_content": true, "encrypted_index": true, "encrypted_stdout": true, "error_code": true, "file_type": true,
	"cache_control": true, "signature": true,
}

// stringSlots are the strings in v, at any depth, but for those of noText and of the attachments in it.
func stringSlots(v any) []Slot {
	var slots []Slot
	switch n := v.(type) {
	case map[string]any:
		if unread(n) {
			return nil
		}
		for _, k := range slices.Sorted(maps.Keys(n)) {
			if !noText[k] {
				slots = append(slots, fieldSlots(n, k)...)
			}
		}
	case []any:
		for i, e := range n {
			if text, ok := e.(string); !ok {
				slots = append(slots, stringSlots(e)...)
			} else if text != "" {
				slots = append(slots, elementSlot(n, i, text))
			}
		}
	}
	return slots
}

// fieldSlots are the strings of m[key], itself one or at any depth in it.
func fieldSlots(m map[string]any, key string) []Slot {
	if _, ok := m[key].(string); ok {
		return nonEmpty(m, key)
	}
	return stringSlots(m[key])
}
