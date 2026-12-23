package apiformat

import (
	"slices"
	"strings"
)

// The Anthropic Messages API (POST /v1/messages).

// anthropicRequestSlots: `system` (a string or text blocks), then the content of each message (see
// contentSlots). The texts of documents are no slots: a guardrail gets them with the attachments (see
// RequestAttachments).
func anthropicRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
	if s, ok := fieldSlot(body, "system"); !ok || s.Text != "" {
		slots, _ = contentSlots(body, "system")
	}
	systemPrompt(ofPart(partSystem, slots))
	var images []string
	for i, m := range asList(body["messages"]) {
		if msg, ok := asMap(m); ok {
			texts, pictures := contentSlots(msg, "content")
			slots, images = append(slots, ofMessage(i, msg, texts)...), append(images, pictures...)
		}
	}
	return slots, images
}

// imageURL is the image of an image block as a URL (a data URL for base64 data).
func imageURL(block map[string]any) string {
	src, ok := asMap(block["source"])
	if !ok {
		return ""
	}
	switch src["type"] {
	case "base64":
		mediaType, _ := src["media_type"].(string)
		data, _ := src["data"].(string)
		if data == "" {
			return ""
		}
		return "data:" + mediaType + ";base64," + data
	case "url":
		url, _ := src["url"].(string)
		return url
	}
	return ""
}

// anthropicResponseSlots: what the server's web searches asked for and found (see webSearchSlots), then
// the non-empty texts of the text blocks and of the results of MCP tools the provider ran.
func anthropicResponseSlots(resp map[string]any) []Slot {
	blocks := asList(resp["content"])
	slots := webSearchSlots(blocks, true, true)
	for _, b := range blocks {
		block, _ := asMap(b)
		switch block["type"] {
		case "text":
			slots = append(slots, nonEmpty(block, "text")...)
		case "mcp_tool_result":
			slots = append(slots, mcpResultSlots([]any{b})...)
		}
	}
	return slots
}

// anthropicStreamSlots: what a stream's web searches found, then what they asked for, and the results of the MCP
// tools the provider ran, which LiteLLM reads of a whole answer alone.
func anthropicStreamSlots(resp map[string]any) []Slot {
	blocks := asList(resp["content"])
	return slices.Concat(webSearchSlots(blocks, true, false), webSearchSlots(blocks, false, true), mcpResultSlots(blocks))
}

// mcpResultSlots are the non-empty texts of the MCP tool results among blocks.
func mcpResultSlots(blocks []any) []Slot {
	var slots []Slot
	for _, b := range blocks {
		block, _ := asMap(b)
		if block["type"] != "mcp_tool_result" {
			continue
		}
		slots = append(slots, nonEmpty(block, "content")...)
		for _, p := range asList(block["content"]) {
			if part, _ := asMap(p); part["type"] == "text" {
				slots = append(slots, nonEmpty(part, "text")...)
			}
		}
	}
	return slots
}

// webSearchSlots are the strings a client reads off the web searches the provider ran: the title and
// the URL of each result, and the query of each search (LiteLLM's _web_search_block_strings).
func webSearchSlots(blocks []any, results, queries bool) []Slot {
	var slots []Slot
	for _, b := range blocks {
		block, _ := asMap(b)
		switch {
		case queries && isServerToolUse(block):
			if input, ok := asMap(block["input"]); ok {
				slots = append(slots, nonEmpty(input, "query")...)
			}
		case results && block["type"] == "web_search_tool_result":
			for _, r := range asList(block["content"]) {
				if result, _ := asMap(r); result["type"] == "web_search_result" {
					slots = append(slots, nonEmpty(result, "title")...)
					slots = append(slots, nonEmpty(result, "url")...)
				}
			}
		}
	}
	return slots
}

// isServerToolUse is whether block is a call of a tool the provider runs.
func isServerToolUse(block map[string]any) bool {
	id, _ := block["id"].(string)
	return block["type"] == "server_tool_use" || block["type"] == "tool_use" && strings.HasPrefix(id, "srvtoolu_")
}

// nonEmpty is the slot of m[key] when it is a string with something in it.
func nonEmpty(m map[string]any, key string) []Slot {
	if s, ok := fieldSlot(m, key); ok && s.Text != "" {
		return []Slot{s}
	}
	return nil
}
