package apiformat

// The OpenAI Responses API (POST /v1/responses).

// toolOutputItemTypes are the input items that carry a tool's output in `output`.
var toolOutputItemTypes = map[string]bool{
	"function_call_output":    true,
	"custom_tool_call_output": true,
	"local_shell_call_output": true,
	"mcp_call_output":         true,
}

// toolOutputTextPartTypes are the parts of a list `output` that carry text.
var toolOutputTextPartTypes = map[string]bool{"input_text": true, "output_text": true, "text": true}

// partTextField is where a content part keeps its text: `refusal` for a refusal, else `text`.
func partTextField(part map[string]any) string {
	if part["type"] == "refusal" {
		return "refusal"
	}
	return "text"
}

// responsesRequestSlots: `instructions` and `system` (see passedSystemSlots), then `input` (a string, or each
// item's string content, the texts of its content parts, and the text of a tool output).
func responsesRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
	var images []string
	if s, ok := fieldSlot(body, "instructions"); ok && s.Text != "" {
		slots = append(slots, s)
	}
	slots = append(slots, passedSystemSlots(body)...)
	if s, ok := fieldSlot(body, "input"); ok {
		return append(slots, s), nil
	}
	for _, it := range asList(body["input"]) {
		item, ok := asMap(it)
		if !ok {
			continue
		}
		if t, _ := item["type"].(string); toolOutputItemTypes[t] {
			slots = append(slots, toolOutputSlots(item)...)
			images = append(images, partImages(asList(item["output"]))...)
			continue
		}
		if s, ok := fieldSlot(item, "content"); ok {
			slots = append(slots, s)
			continue
		}
		for _, p := range asList(item["content"]) {
			part, ok := asMap(p)
			if !ok {
				continue
			}
			if s, ok := fieldSlot(part, partTextField(part)); ok {
				slots = append(slots, s)
			}
		}
		images = append(images, partImages(asList(item["content"]))...)
	}
	return slots, images
}

// passedSystemSlots are the texts of a `system` in a request of an API without that field, a string or a list
// of blocks: a translated call passes it on, and Anthropic reads it as its system prompt. LiteLLM's guardrails
// do not read it.
func passedSystemSlots(body map[string]any) []Slot {
	if s, ok := fieldSlot(body, "system"); ok {
		if s.Text == "" {
			return nil
		}
		return []Slot{s}
	}
	var slots []Slot
	for _, b := range asList(body["system"]) {
		if block, ok := asMap(b); ok {
			if s, ok := fieldSlot(block, "text"); ok {
				slots = append(slots, s)
			}
		}
	}
	return slots
}

// partImages are the image URLs of the input_image parts among parts.
func partImages(parts []any) []string {
	var images []string
	for _, p := range parts {
		part, ok := asMap(p)
		if !ok || part["type"] != "input_image" {
			continue
		}
		if url, ok := part["image_url"].(string); ok && url != "" {
			images = append(images, url)
		}
	}
	return images
}

// unreadableParts are the content parts that are neither text nor an image: no guardrail reads them.
var unreadableParts = map[string]bool{
	"file": true, "input_file": true, "input_audio": true, "video_url": true, "audio_url": true,
	"document": true, "container_upload": true,
}

// responsesAttachments names the parts of the input, and of its tool outputs, that are neither text
// nor an image given inline or by URL: files, audio, video, and images given by file id.
func responsesAttachments(body map[string]any) []string {
	var out []string
	for _, it := range asList(body["input"]) {
		item, ok := asMap(it)
		if !ok {
			continue
		}
		parts := asList(item["content"])
		if t, _ := item["type"].(string); toolOutputItemTypes[t] {
			parts = asList(item["output"])
		}
		for _, p := range parts {
			part, ok := asMap(p)
			if !ok {
				continue
			}
			t, _ := part["type"].(string)
			switch {
			case unreadableParts[t]:
				out = append(out, t)
			case t == "input_image":
				if url, _ := part["image_url"].(string); url == "" {
					if _, ok := part["file_id"]; ok {
						out = append(out, "input_image (file)")
					} else {
						out = append(out, "input_image")
					}
				}
			}
		}
	}
	return out
}

func toolOutputSlots(item map[string]any) []Slot {
	if s, ok := fieldSlot(item, "output"); ok {
		if s.Text == "" {
			return nil
		}
		return []Slot{s}
	}
	var slots []Slot
	for _, p := range asList(item["output"]) {
		part, ok := asMap(p)
		if !ok {
			continue
		}
		if t, _ := part["type"].(string); !toolOutputTextPartTypes[t] {
			continue
		}
		if s, ok := fieldSlot(part, "text"); ok && s.Text != "" {
			slots = append(slots, s)
		}
	}
	return slots
}

// responsesResponseSlots: the non-empty texts of the content parts of every output item (tool calls and
// reasoning have none).
func responsesResponseSlots(resp map[string]any) []Slot {
	var slots []Slot
	for _, it := range asList(resp["output"]) {
		item, ok := asMap(it)
		if !ok {
			continue
		}
		for _, p := range asList(item["content"]) {
			part, ok := asMap(p)
			if !ok {
				continue
			}
			if s, ok := fieldSlot(part, partTextField(part)); ok && s.Text != "" {
				slots = append(slots, s)
			}
		}
	}
	return slots
}
