package apiformat

// The Anthropic Messages API (POST /v1/messages).

// anthropicRequestSlots: `system` (a string or text blocks), then each message's string content, its
// text blocks and the content of its tool results.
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
			case "text":
				if s, ok := fieldSlot(block, "text"); ok {
					slots = append(slots, s)
				}
			case "tool_result":
				if s, ok := fieldSlot(block, "content"); ok {
					if s.Text != "" {
						slots = append(slots, s)
					}
				} else {
					slots = append(slots, textBlockSlots(asList(block["content"]))...)
				}
			case "image":
				if url := imageURL(block); url != "" {
					images = append(images, url)
				}
			}
		}
	}
	return slots, images
}

func textBlockSlots(blocks []any) []Slot {
	var slots []Slot
	for _, b := range blocks {
		block, ok := asMap(b)
		if !ok || block["type"] != "text" {
			continue
		}
		if s, ok := fieldSlot(block, "text"); ok {
			slots = append(slots, s)
		}
	}
	return slots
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
