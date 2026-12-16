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

// responsesRequestSlots: `instructions`, then `input` (a string, or each item's string content, the
// texts of its content parts, and the text of a tool output).
func responsesRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
	var images []string
	if s, ok := fieldSlot(body, "instructions"); ok && s.Text != "" {
		slots = append(slots, s)
	}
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
			if part["type"] == "input_image" {
				if url, ok := part["image_url"].(string); ok && url != "" {
					images = append(images, url)
				}
			}
		}
	}
	return slots, images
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
