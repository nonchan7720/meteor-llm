package apiformat

import (
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
)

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

// placeKind is what a text of a Responses answer is.
type placeKind int

const (
	placeAnswer placeKind = iota + 1
	placeSummary
	// placeContent is a reasoning item's content, placeContentOnly that of an item without a
	// summary, which LiteLLM streams as its summary too
	placeContent
	placeContentOnly
	placeThinking
	placeCompaction
	// placeProvider is a thinking block of the response's provider_specific_fields
	placeProvider
)

// place is where a text of a Responses answer is: a part of an output item. Its events in a stream
// name the same place.
type place struct {
	kind         placeKind
	output, part int
}

// deliver tells of a text written back to a place; nil when nobody asks.
type deliver func(at place, v string)

// responsesResponseSlots: the non-empty texts of the content parts of every output item but the
// reasoning ones, whose texts are scanned on their own (see reasoningSlots), and the summary a
// compaction item keeps; a tool call has none.
func responsesResponseSlots(resp map[string]any, to deliver) []Slot {
	var slots []Slot
	for i, it := range asList(resp["output"]) {
		item, ok := asMap(it)
		if !ok || item["type"] == "reasoning" {
			continue
		}
		if s, ok := compactionSlot(item); ok {
			slots = append(slots, s.placed(place{placeCompaction, i, 0}, to))
			continue
		}
		slots = append(slots, partSlots(item["content"], place{placeAnswer, i, 0}, to)...)
	}
	return slots
}

// compactionSlot is the summary of a compaction item, which LiteLLM keeps in its encrypted_content.
func compactionSlot(item map[string]any) (Slot, bool) {
	encrypted, _ := item["encrypted_content"].(string)
	summary, ok := thinking.Compaction(encrypted)
	if item["type"] != "compaction" || !ok {
		return Slot{}, false
	}
	return Slot{Text: summary, Set: func(v string) {
		item["encrypted_content"] = thinking.WithCompaction(encrypted, v)
	}}, true
}

// partSlots are the non-empty texts of parts, the first of which is at.
func partSlots(parts any, at place, to deliver) []Slot {
	var slots []Slot
	for i, p := range asList(parts) {
		part, ok := asMap(p)
		if !ok {
			continue
		}
		if s, ok := fieldSlot(part, partTextField(part)); ok && s.Text != "" {
			set := s.Set
			s.Set = func(v string) { set(v); hideTokens(part) }
			slots = append(slots, s.placed(place{at.kind, at.output, i}, to))
		}
	}
	return slots
}

// placed is s at the place at of a Responses answer.
func (s Slot) placed(at place, to deliver) Slot {
	set := s.Set
	s.at = at
	if to != nil {
		s.Set = func(v string) { set(v); to(at, v) }
	}
	return s
}

// reasoningSlots are the texts a Responses answer keeps of what the model thought (LiteLLM's
// _response_reasoning_texts): each reasoning item's summary, content, and the thinking blocks its
// encrypted_content carries, then those of provider_specific_fields.
func reasoningSlots(resp map[string]any, to deliver) []Slot {
	var slots []Slot
	for i, it := range asList(resp["output"]) {
		if item, ok := asMap(it); ok && item["type"] == "reasoning" {
			slots = append(slots, reasoningItemSlots(item, i, to)...)
		}
	}
	fields, _ := asMap(resp["provider_specific_fields"])
	for i, b := range asList(fields["thinking_blocks"]) {
		if block, ok := asMap(b); ok {
			if s, ok := fieldSlot(block, "thinking"); ok && s.Text != "" {
				s.Set = func(v string) { thinking.SetText(block, v) }
				slots = append(slots, s.placed(place{placeProvider, -1, i}, to))
			}
		}
	}
	return slots
}

func reasoningItemSlots(item map[string]any, output int, to deliver) []Slot {
	content := placeContent
	if len(asList(item["summary"])) == 0 {
		content = placeContentOnly
	}
	slots := append(partSlots(item["summary"], place{placeSummary, output, 0}, to),
		partSlots(item["content"], place{content, output, 0}, to)...)
	encrypted, _ := item["encrypted_content"].(string)
	texts := thinking.Texts(encrypted)
	for _, i := range slices.Sorted(maps.Keys(texts)) {
		s := Slot{Text: texts[i], Set: func(v string) { setThinking(item, i, v) }}
		slots = append(slots, s.placed(place{placeThinking, output, i}, to))
	}
	return slots
}

func setThinking(item map[string]any, index int, v string) {
	if encrypted, ok := item["encrypted_content"].(string); ok {
		item["encrypted_content"] = thinking.WithText(encrypted, index, v)
	}
}

// distinct merges the slots with the same text into the first of them (a summary often comes back as
// thinking): the text is scanned once, and written back to each of its places.
func distinct(slots []Slot) []Slot {
	var out []Slot
	at := map[string]int{}
	for _, s := range slots {
		i, seen := at[s.Text]
		if !seen {
			at[s.Text] = len(out)
			out = append(out, s)
			continue
		}
		first := out[i].Set
		out[i].Set = func(v string) { first(v); s.Set(v) }
	}
	return out
}
