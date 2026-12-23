package apiformat

// The Anthropic Messages API (POST /v1/messages).

// anthropicRequestSlots: `system` (a string or text blocks), then each message's string content, its
// blocks with a text and the content of its tool results. The texts of documents are no slots: a
// guardrail gets them with the attachments (see RequestAttachments).
func anthropicRequestSlots(body map[string]any) ([]Slot, []string) {
	var slots []Slot
	var images []string
	if s, ok := fieldSlot(body, "system"); ok {
		if s.Text != "" {
			slots = append(slots, s)
		}
	} else {
		slots = append(slots, textBlockSlots(asList(body["system"]))...)
	}
	for _, m := range asList(body["messages"]) {
		msg, ok := asMap(m)
		if !ok {
			continue
		}
		if s, ok := fieldSlot(msg, "content"); ok {
			slots = append(slots, s)
			continue
		}
		for _, b := range asList(msg["content"]) {
			block, ok := asMap(b)
			if !ok {
				continue
			}
			switch block["type"] {
			case "tool_result", "mcp_tool_result":
				if s, ok := fieldSlot(block, "content"); ok {
					if s.Text != "" {
						slots = append(slots, s)
					}
				} else {
					inner := asList(block["content"])
					slots = append(slots, textBlockSlots(inner)...)
					images = append(images, blockImages(inner)...)
				}
				continue
			case "image":
				if url := imageURL(block); url != "" {
					images = append(images, url)
				}
			}
			// any other block with a text is read, as LiteLLM reads it
			if s, ok := fieldSlot(block, "text"); ok {
				slots = append(slots, s)
			}
		}
	}
	return slots, images
}

// textBlockSlots are the texts of blocks, of any type.
func textBlockSlots(blocks []any) []Slot {
	var slots []Slot
	for _, b := range blocks {
		block, ok := asMap(b)
		if !ok {
			continue
		}
		if s, ok := fieldSlot(block, "text"); ok {
			slots = append(slots, s)
		}
	}
	return slots
}

// blockImages are the images of the image blocks among blocks.
func blockImages(blocks []any) []string {
	var images []string
	for _, b := range blocks {
		if block, ok := asMap(b); ok && block["type"] == "image" {
			if url := imageURL(block); url != "" {
				images = append(images, url)
			}
		}
	}
	return images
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

// anthropicResponseSlots: the non-empty text blocks of the content.
func anthropicResponseSlots(resp map[string]any) []Slot {
	var slots []Slot
	for _, b := range asList(resp["content"]) {
		block, ok := asMap(b)
		if !ok || block["type"] != "text" {
			continue
		}
		if s, ok := fieldSlot(block, "text"); ok && s.Text != "" {
			slots = append(slots, s)
		}
	}
	return slots
}
