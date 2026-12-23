package apiformat

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// maxDocumentDepth is how deep the documents given as blocks are read; a deeper one cannot be scanned.
const maxDocumentDepth = 3

// toolOutputAttachmentTypes are the Responses input items whose `output` is searched for attachments.
var toolOutputAttachmentTypes = map[string]bool{
	"function_call_output": true, "custom_tool_call_output": true, "computer_call_output": true,
	"local_shell_call_output": true, "mcp_call_output": true,
}

// unreadableParts are the content parts that are neither text nor an image: no guardrail reads them.
var unreadableParts = map[string]bool{
	"file": true, "input_file": true, "input_audio": true, "video_url": true, "audio_url": true,
	"document": true, "container_upload": true,
}

// attachmentBlock is a content block, and how many documents it is in.
type attachmentBlock struct {
	block map[string]any
	depth int
	// in says where it is, of one in a block that LiteLLM does not look into
	in string
}

// RequestAttachments returns what a request carries beside its texts, in order: its images, the texts
// of its documents, and the content no guardrail reads (files, audio, documents that are not text), so
// a guardrail that must see everything can refuse it (LiteLLM's find_request_attachments).
func RequestAttachments(callType hook.CallType, body map[string]any) []guardrail.Attachment {
	var blocks []attachmentBlock
	classify := classifyOpenAIBlock
	switch callType {
	case hook.CallTypeAnthropicMessages:
		classify = classifyAnthropicBlock
		blocks = messageBlocks(body["messages"])
	case hook.CallTypeCompletion:
		blocks = messageBlocks(body["messages"])
	case hook.CallTypeResponses:
		for item := range objects(body["input"]) {
			content := item["content"]
			if t, _ := item["type"].(string); toolOutputAttachmentTypes[t] {
				content = item["output"]
			}
			for block := range objects(blocksOf(content)) {
				blocks = appendDocument(blocks, attachmentBlock{block: block})
			}
		}
	}
	out := classified(blocks, classify)
	if callType == hook.CallTypeResponses || callType == hook.CallTypeCompletion || callType == hook.CallTypeAnthropicMessages {
		blocks = nil
		for part := range objects(slices.Collect(promptParts(body))) {
			blocks = appendDocument(blocks, attachmentBlock{block: part})
		}
		out = append(out, classified(blocks, classifyOpenAIBlock)...)
	}
	return out
}

// classified are the attachments among blocks, as classify tells them.
func classified(blocks []attachmentBlock, classify func(map[string]any) (guardrail.Attachment, bool)) []guardrail.Attachment {
	var out []guardrail.Attachment
	for _, b := range blocks {
		if b.depth >= maxDocumentDepth && documentBlocks(b.block) != nil {
			out = append(out, guardrail.Attachment{Label: "document (nested too deep)" + b.in})
			continue
		}
		text := documentText(b)
		a, ok := classify(b.block)
		switch {
		case ok && b.block["type"] == "document":
			a.Label, a.Text, a.Unscannable = a.Label+b.in, text, true
			out = append(out, a)
		case ok:
			a.Label += b.in
			out = append(out, a)
		case text != "":
			out = append(out, guardrail.Attachment{Label: "document", Text: text})
		}
	}
	return out
}

// messageBlocks are the blocks of the content of each of messages, and those in the results of tools.
func messageBlocks(messages any) []attachmentBlock {
	var blocks []attachmentBlock
	for i, m := range asList(messages) {
		msg, _ := asMap(m)
		for j, b := range blocksOf(msg["content"]) {
			block, ok := asMap(b)
			if !ok {
				continue
			}
			in := ""
			if t, _ := block["type"].(string); t != "tool_result" {
				if !serverResults[t] {
					t = "a content block"
				}
				in = fmt.Sprintf(" in %s (messages[%d].content[%d])", t, i, j)
			}
			blocks = appendDocument(blocks, attachmentBlock{block: block})
			if !unread(block) {
				blocks = appendContent(blocks, block["content"], in)
			}
		}
	}
	return blocks
}

// serverResults are the blocks with what a tool that the provider ran found.
var serverResults = map[string]bool{
	"web_search_tool_result": true, "web_fetch_tool_result": true, "code_execution_tool_result": true, "mcp_tool_result": true,
	"bash_code_execution_tool_result": true, "text_editor_code_execution_tool_result": true, "tool_search_tool_result": true,
}

// appendContent appends the blocks of content, which is in the block that in says, and those in them, at any depth.
func appendContent(blocks []attachmentBlock, content any, in string) []attachmentBlock {
	for block := range objects(blocksOf(content)) {
		blocks = appendDocument(blocks, attachmentBlock{block: block, in: in})
		if !unread(block) {
			blocks = appendContent(blocks, block["content"], in)
		}
	}
	return blocks
}

// objects are the objects of the list v.
func objects(v any) func(func(map[string]any) bool) {
	return func(yield func(map[string]any) bool) {
		for _, e := range asList(v) {
			if m, ok := asMap(e); ok && !yield(m) {
				return
			}
		}
	}
}

// appendDocument appends b and, for a document given as blocks, the blocks in it.
func appendDocument(blocks []attachmentBlock, b attachmentBlock) []attachmentBlock {
	blocks = append(blocks, b)
	if b.depth >= maxDocumentDepth {
		return blocks
	}
	for inner := range objects(documentBlocks(b.block)) {
		blocks = appendDocument(blocks, attachmentBlock{block: inner, depth: b.depth + 1, in: b.in})
	}
	return blocks
}

// documentBlocks is the content of a document given as content (a string or blocks), nil for any
// other block.
func documentBlocks(block map[string]any) any {
	src, _ := asMap(block["source"])
	if block["type"] != "document" || src["type"] != "content" {
		return nil
	}
	if src["content"] == nil {
		return []any{}
	}
	return src["content"]
}

// documentText is the text of b that belongs to a document: a document's title, context and text, or a
// text block in one.
func documentText(b attachmentBlock) string {
	if b.depth > 0 && b.block["type"] == "text" {
		text, _ := b.block["text"].(string)
		return text
	}
	if b.block["type"] != "document" {
		return ""
	}
	src, _ := asMap(b.block["source"])
	var text any
	switch src["type"] {
	case "text":
		text = src["data"]
	case "content":
		text = src["content"]
	}
	var parts []string
	for _, v := range []any{b.block["title"], b.block["context"], text} {
		if s, _ := v.(string); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func classifyOpenAIBlock(block map[string]any) (guardrail.Attachment, bool) {
	t, _ := block["type"].(string)
	switch t {
	case "image", "document":
		return classifyAnthropicBlock(block)
	case "image_url", "input_image", "computer_screenshot":
		url := chatImageURL(block)
		if !strings.HasPrefix(url, "data:") {
			return guardrail.Attachment{Label: t + " (remote URL or file id)"}, true
		}
		return guardrail.Attachment{Label: t, Image: url}, true
	}
	return guardrail.Attachment{Label: t}, unreadableParts[t]
}

func classifyAnthropicBlock(block map[string]any) (guardrail.Attachment, bool) {
	src, _ := asMap(block["source"])
	switch block["type"] {
	case "image":
		if src["type"] != "base64" {
			return guardrail.Attachment{Label: "image (url or file source)"}, true
		}
		mediaType, _ := src["media_type"].(string)
		data, _ := src["data"].(string)
		return guardrail.Attachment{Label: "image", Image: "data:" + mediaType + ";base64," + data}, true
	case "document":
		return guardrail.Attachment{Label: "document"}, !slices.Contains([]any{"text", "content"}, src["type"])
	case "container_upload":
		return guardrail.Attachment{Label: "container_upload"}, true
	}
	return guardrail.Attachment{}, false
}
