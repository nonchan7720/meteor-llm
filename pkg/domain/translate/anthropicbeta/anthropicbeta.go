// Package anthropicbeta is the anthropic-beta header as LiteLLM makes it: the betas of the client, of
// the deployment's extra_headers and of the request's own features in one sorted list, and those a
// provider takes of them (anthropic_beta_headers_config.json).
package anthropicbeta

import (
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/threads"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Header is the name of the header.
const Header = "Anthropic-Beta"

// Split are the betas of header values, each a comma-separated list: trimmed, without the empty ones.
func Split(values ...string) []string {
	var out []string
	for _, v := range values {
		for b := range strings.SplitSeq(v, ",") {
			if b = strings.TrimSpace(b); b != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

// Join is betas as the header LiteLLM sends: each once, sorted and joined with "," ("" for none).
func Join(betas []string) string {
	out := slices.Clone(betas)
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ",")
}

// Merge is merge_anthropic_beta_headers: the betas of header values in one.
func Merge(values ...string) string { return Join(Split(values...)) }

// InHeaders are the values of the anthropic-beta header among extra headers, whatever its case.
func InHeaders(headers map[string]string) []string {
	var out []string
	for k, v := range headers {
		if http.CanonicalHeaderKey(k) == Header {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// Supported are the betas of column (Anthropic, BedrockConverse) among betas, under the provider's names,
// each once and sorted (filter_and_transform_beta_headers): one the column does not list is dropped.
func Supported(column map[string]string, betas []string) []string {
	var out []string
	for _, b := range betas {
		if name := column[b]; name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// The betas a Messages request's own features need.
const (
	ToolSearch            = "advanced-tool-use-2025-11-20"
	Compaction            = "compact-2026-09-04"
	DangerousToolUse      = "dangerous-tool-use-2026-09-03"
	PerTurnControl        = "per-turn-control-2026-07-01"
	MessageThreads        = "message-threads-2026-08-12"
	toolChanges           = "mid-conversation-tool-changes-2026-07-01"
	compactEdits          = "compact-2026-01-12"
	contextManagement     = "context-management-2025-06-27"
	structuredOutputs     = "structured-outputs-2025-11-13"
	fastMode              = "fast-mode-2026-02-01"
	advisorTool           = "advisor-tool-2026-03-01"
	thinkingUpdates       = "thinking-display-updates-2026-08-18"
	thinkingBlockBinding  = "thinking-binding-controls-2026-08-01"
	compactEditType       = "compact_20260112"
	openAICompactionEntry = "compaction"
)

// Messages is the anthropic-beta header LiteLLM sends Anthropic's Messages API with body, the request
// as it is sent (AnthropicMessagesConfig._update_headers_with_anthropic_beta): existing, the betas the
// client and the deployment name, with those the request's features need. The messages of a
// request that continues a message thread are not read, as LiteLLM reads none then.
func Messages(body map[string]any, existing []string) string {
	betas := slices.Clone(existing)
	add := func(b string, used bool) {
		if used {
			betas = append(betas, b)
		}
	}
	var messages []map[string]any
	if !threads.Continues(body["thread"]) {
		messages = jsonvalue.Maps(body["messages"])
	}
	tools := jsonvalue.Maps(body["tools"])
	add(Compaction, body["compaction"] != nil || slices.ContainsFunc(messages, SignedCompaction))
	betas = append(betas, contextManagementBetas(body["context_management"])...)
	add(structuredOutputs, body["output_format"] != nil || jsonvalue.Map(body["output_config"])["format"] != nil)
	add(fastMode, body["speed"] == "fast")
	add(DangerousToolUse, body["safeguards"] != nil)
	add(PerTurnControl, slices.ContainsFunc(messages, func(m map[string]any) bool { _, ok := m["output_config"]; return ok }))
	add(MessageThreads, body["thread"] != nil)
	add(advisorTool, slices.ContainsFunc(tools, func(t map[string]any) bool { return t["type"] == "advisor_20260301" }))
	add(ToolSearch, ToolSearchUsed(tools))
	betas = append(betas, Thinking(body["thinking"])...)
	add(toolChanges, slices.ContainsFunc(messages, ToolChange))
	return Join(betas)
}

// contextManagementBetas is context_management_betas: the beta of the compaction edits and that of the
// others. OpenAI's list is read as the compaction edits LiteLLM maps it to.
func contextManagementBetas(cm any) []string {
	var compact, other bool
	if list, ok := cm.([]any); ok {
		compact = slices.ContainsFunc(jsonvalue.Maps(list), func(e map[string]any) bool { return e["type"] == openAICompactionEntry })
	}
	for _, e := range jsonvalue.Maps(jsonvalue.Map(cm)["edits"]) {
		if e["type"] == compactEditType {
			compact = true
		} else {
			other = true
		}
	}
	var out []string
	if compact {
		out = append(out, compactEdits)
	}
	if other {
		out = append(out, contextManagement)
	}
	return out
}

// Thinking are the betas a thinking parameter needs (AnthropicModelInfo.thinking_betas).
func Thinking(thinking any) []string {
	th := jsonvalue.Map(thinking)
	var out []string
	if (th["type"] == "adaptive" || th["type"] == "enabled") && th["display"] == "updates" {
		out = append(out, thinkingUpdates)
	}
	if _, ok := th["block_binding"]; ok {
		out = append(out, thinkingBlockBinding)
	}
	return out
}

// ToolChange is whether a message is a mid-conversation system message adding or removing a tool.
func ToolChange(m map[string]any) bool {
	if m["role"] != "system" {
		return false
	}
	return slices.ContainsFunc(jsonvalue.Maps(m["content"]), func(b map[string]any) bool {
		return (b["type"] == "tool_addition" || b["type"] == "tool_removal") &&
			jsonvalue.Map(b["tool"])["type"] == "tool_reference"
	})
}

// SignedCompaction is whether a message carries a signed compaction block.
func SignedCompaction(m map[string]any) bool {
	return slices.ContainsFunc(jsonvalue.Maps(m["content"]), func(b map[string]any) bool {
		s, ok := b["signature"].(string)
		return b["type"] == "compaction" && ok && s != ""
	})
}

// ToolSearchUsed is whether one of the tools is a tool search tool.
func ToolSearchUsed(tools []map[string]any) bool {
	return slices.ContainsFunc(tools, func(t map[string]any) bool {
		return t["type"] == "tool_search_tool_regex_20251119" || t["type"] == "tool_search_tool_bm25_20251119"
	})
}
