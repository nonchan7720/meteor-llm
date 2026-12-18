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
					inner := asList(block["content"])
					slots = append(slots, textBlockSlots(inner)...)
					images = append(images, blockImages(inner)...)
				}
			case "image":
				if url := imageURL(block); url != "" {
					images = append(images, url)
				}
			case "document":
				slots = append(slots, documentSlots(block)...)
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

// documentSlots are the texts of a document block whose source is text: plain text, or text blocks.
func documentSlots(block map[string]any) []Slot {
	src, ok := asMap(block["source"])
	if !ok {
		return nil
	}
	switch src["type"] {
	case "text":
		if s, ok := fieldSlot(src, "data"); ok && s.Text != "" {
			return []Slot{s}
		}
	case "content":
		return textBlockSlots(asList(src["content"]))
	}
	return nil
}

// anthropicAttachments names the blocks that are neither text nor an image given inline or by URL:
// documents that are not text, images given by file id, and container uploads.
func anthropicAttachments(body map[string]any) []string {
	var out []string
	label := func(block map[string]any) {
		switch block["type"] {
		case "image":
			src, _ := asMap(block["source"])
			switch t, _ := src["type"].(string); t {
			case "base64", "url":
			case "":
				out = append(out, "image")
			default:
				out = append(out, "image ("+t+")")
			}
		case "document":
			src, _ := asMap(block["source"])
			if t := src["type"]; t != "text" && t != "content" {
				out = append(out, "document")
			}
		case "container_upload":
			out = append(out, "container_upload")
		}
	}
	for _, m := range asList(body["messages"]) {
		msg, ok := asMap(m)
		if !ok {
			continue
		}
		for _, b := range asList(msg["content"]) {
			block, ok := asMap(b)
			if !ok {
				continue
			}
			label(block)
			if block["type"] == "tool_result" {
				for _, inner := range asList(block["content"]) {
					if ib, ok := asMap(inner); ok {
						label(ib)
					}
				}
			}
		}
	}
	return out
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
