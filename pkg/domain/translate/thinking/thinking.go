// Package thinking reads and writes the thinking blocks LiteLLM keeps in a Responses reasoning item
// (its reasoning_items.py): Claude's signed thinking blocks travel inside the item's
// encrypted_content as a compact JSON array, so the next request can send them back for Anthropic to
// verify. The summary of a compaction travels in its item the same way (compaction_items.py).
package thinking

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// WrappedPrefix starts an encrypted_content that names the model it came from.
const WrappedPrefix = "litellm_enc:"

// Verifiable is whether block is a thinking block with a signature, or a redacted block with data.
func Verifiable(block map[string]any) bool {
	switch block["type"] {
	case "thinking":
		return jsonvalue.Truthy(block["signature"])
	case "redacted_thinking":
		return jsonvalue.Truthy(block["data"])
	}
	return false
}

// Encode keeps the verifiable blocks; ok is false when none is left.
func Encode(blocks []any) (string, bool) {
	kept := verifiable(blocks)
	if len(kept) == 0 {
		return "", false
	}
	return pytext.DumpsCompact(kept), true
}

// Decode reads the verifiable blocks back from a JSON array; nil when there are none (an opaque
// provider blob, a single object, an array of something else).
func Decode(encrypted any) []any {
	s, ok := jsonvalue.Text(encrypted)
	if !ok {
		return nil
	}
	return verifiable(members(s))
}

func verifiable(members []any) []any {
	var blocks []any
	for _, m := range members {
		if block, ok := jsonvalue.Object(m); ok && Verifiable(block) {
			blocks = append(blocks, block)
		}
	}
	return blocks
}

// members are the members of the JSON array s is; nil when it is something else.
func members(s string) []any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var out []any
	if err := dec.Decode(&out); err != nil || dec.More() {
		return nil
	}
	return out
}

// Unwrap strips the "litellm_enc:{base64 model id};" prefix LiteLLM's routing adds
// (ResponsesAPIRequestUtils.unwrap_encrypted_content_with_model_id).
func Unwrap(content string) string {
	if !strings.HasPrefix(content, WrappedPrefix) {
		return content
	}
	meta, original, found := strings.Cut(content, ";")
	if !found {
		return content
	}
	encoded := strings.TrimPrefix(meta, WrappedPrefix)
	if missing := len(encoded) % 4; missing != 0 {
		encoded += strings.Repeat("=", 4-missing)
	}
	if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
		return content
	}
	return original
}

// Masked is whether a guardrail changed a thinking block that encrypted carries (WithText).
func Masked(encrypted string) bool {
	return slices.ContainsFunc(members(Unwrap(encrypted)), masked)
}

func masked(m any) bool {
	block, _ := jsonvalue.Object(m)
	return block["type"] == "thinking" && block["signature"] == ""
}

// Texts are the texts of the thinking blocks encrypted carries, by the block's position
// (thinking_block_texts); none for a provider's opaque content.
func Texts(encrypted string) map[int]string {
	all := members(Unwrap(encrypted))
	if len(verifiable(all)) == 0 && !slices.ContainsFunc(all, masked) {
		return nil
	}
	texts := map[int]string{}
	for i, m := range all {
		if block, ok := jsonvalue.Object(m); ok && block["type"] == "thinking" {
			if t, ok := jsonvalue.Text(block["thinking"]); ok && t != "" {
				texts[i] = t
			}
		}
	}
	return texts
}

// WithText is encrypted with text as the thinking of its block at index (with_thinking_text). The block
// loses its signature, which is of what the model wrote: Anthropic refuses the block with it, so it is
// not to be sent back.
func WithText(encrypted string, index int, text string) string {
	if _, ok := Texts(encrypted)[index]; !ok {
		return encrypted
	}
	original := Unwrap(encrypted)
	all := members(original)
	block, _ := jsonvalue.Object(all[index])
	SetText(block, text)
	return strings.TrimSuffix(encrypted, original) + pytext.DumpsCompact(all)
}

// SetText writes text as the thinking of block, whose signature is then not of it any more.
func SetText(block map[string]any, text string) {
	block["thinking"] = text
	if jsonvalue.Truthy(block["signature"]) {
		block["signature"] = ""
	}
}

// Compaction is the summary of the compaction block encrypted is (decode_compaction_item); ok is false
// for anything else, such as a provider's opaque content.
func Compaction(encrypted string) (summary string, ok bool) {
	block := compactionBlock(encrypted)
	summary, _ = jsonvalue.Text(block["content"])
	return summary, summary != ""
}

// WithCompaction is encrypted with summary as the summary it carries (with_compaction_summary).
func WithCompaction(encrypted, summary string) string {
	block := compactionBlock(encrypted)
	if block == nil {
		return encrypted
	}
	block["content"] = summary
	return strings.TrimSuffix(encrypted, Unwrap(encrypted)) + pytext.DumpsCompact(block)
}

func compactionBlock(encrypted string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(Unwrap(encrypted)))
	dec.UseNumber()
	var block map[string]any
	if err := dec.Decode(&block); err != nil || dec.More() || block["type"] != "compaction" {
		return nil
	}
	return block
}
