package bedrockinvoke

import (
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// computerToolBetas are the betas of the computer tool versions.
var computerToolBetas = map[string]string{
	"computer_20251124": "computer-use-2025-11-24",
	"computer_20250124": "computer-use-2025-01-24",
	"computer_20241022": "computer-use-2024-10-22",
}

// contextManagementEditBetas are the context_management edits InvokeModel takes, with the beta of each.
var contextManagementEditBetas = map[string]string{
	"compact_20260112":         "compact-2026-01-12",
	"clear_tool_uses_20250919": "context-management-2025-06-27",
}

const (
	advancedToolUseBeta = "advanced-tool-use-2025-11-20"
	toolSearchToolBeta  = "tool-search-tool-2025-10-19"
	perTurnControlBeta  = "per-turn-control-2026-07-01"
	compactionBeta      = "compact-2026-09-04"
	dangerousToolBeta   = "dangerous-tool-use-2026-09-03"
)

// betas is the anthropic_beta of the InvokeModel body: the client's betas and those the request's features
// need, as Bedrock names them, without those Bedrock does not take. It filters req's context_management
// to the edits InvokeModel takes. params are the request's parameters, req the body being made.
func betas(model string, c capabilities, params, req map[string]any, header http.Header) ([]string, error) {
	tools := jsonvalue.Maps(params["tools"])
	var user []string
	if h := strings.Join(header.Values("Anthropic-Beta"), ","); h != "" {
		for b := range strings.SplitSeq(h, ",") {
			user = append(user, strings.TrimSpace(b))
		}
	}
	set := map[string]bool{}
	for _, b := range user {
		set[b] = true
	}
	if !c.adaptive && effortUsed(model, params) {
		set["effort-2025-11-24"] = true
	}
	for _, t := range tools {
		if typ, ok := t["type"].(string); ok && strings.HasPrefix(typ, "computer_") {
			if beta := computerToolBetas[typ]; beta != "" {
				set[beta] = true
			}
			break
		}
	}
	outgoing := jsonvalue.Maps(req["messages"])
	if slices.ContainsFunc(outgoing, func(m map[string]any) bool { _, ok := m["output_config"]; return ok }) {
		set["mid-conversation-output-config-2026-07-01"] = true
	}
	if slices.ContainsFunc(outgoing, toolChange) {
		set["mid-conversation-tool-changes-2026-07-01"] = true
	}
	if th := jsonvalue.Map(req["thinking"]); th != nil {
		if (th["type"] == "adaptive" || th["type"] == "enabled") && th["display"] == "updates" {
			set["thinking-display-updates-2026-08-18"] = true
		}
		if _, ok := th["block_binding"]; ok {
			set["thinking-binding-controls-2026-08-01"] = true
		}
	}
	for _, t := range jsonvalue.List(params["tools"]) {
		eager, err := eagerInputStreaming(t)
		if err != nil {
			return nil, err
		}
		if eager {
			set["fine-grained-tool-streaming-2025-05-14"] = true
			break
		}
	}
	if params["safeguards"] != nil {
		set[dangerousToolBeta] = true
	} else {
		delete(set, dangerousToolBeta)
	}
	filterContextManagement(req, set)
	if _, ok := req["compaction"].(map[string]any); ok || slices.ContainsFunc(outgoing, signedCompaction) {
		set[compactionBeta] = true
	}
	if toolSearchUsed(tools) && !programmaticToolCalling(tools) && !inputExamples(tools) {
		delete(set, advancedToolUseBeta)
		if c.toolSearch {
			set[toolSearchToolBeta] = true
		}
	}

	var out []string
	for b := range set {
		if mapped := bedrockBetas[strings.TrimSpace(b)]; mapped != "" && !slices.Contains(out, mapped) {
			out = append(out, mapped)
		}
	}
	if c.perTurnControl && slices.Contains(user, perTurnControlBeta) && !slices.Contains(out, perTurnControlBeta) {
		out = append(out, perTurnControlBeta)
	}
	slices.Sort(out)
	return out, nil
}

// effortUsed is whether the request sets an effort that needs the effort beta.
func effortUsed(model string, params map[string]any) bool {
	lower := strings.ToLower(model)
	if strings.Contains(lower, "opus-4-5") || strings.Contains(lower, "opus_4_5") {
		if e, ok := params["reasoning_effort"].(string); ok && e != "" {
			return true
		}
	}
	e, ok := jsonvalue.Map(params["output_config"])["effort"].(string)
	return ok && e != ""
}

// toolChange is whether a message is a mid-conversation system message adding or removing a tool.
func toolChange(m map[string]any) bool {
	if m["role"] != "system" {
		return false
	}
	return slices.ContainsFunc(jsonvalue.Maps(m["content"]), func(b map[string]any) bool {
		return (b["type"] == "tool_addition" || b["type"] == "tool_removal") &&
			jsonvalue.Map(b["tool"])["type"] == "tool_reference"
	})
}

// signedCompaction is whether a message carries a signed compaction block.
func signedCompaction(m map[string]any) bool {
	return slices.ContainsFunc(jsonvalue.Maps(m["content"]), func(b map[string]any) bool {
		s, ok := b["signature"].(string)
		return b["type"] == "compaction" && ok && s != ""
	})
}

// eagerInputStreaming is a tool's eager_input_streaming (or that of its function), which must be a boolean.
func eagerInputStreaming(tool any) (bool, error) {
	t, ok := tool.(map[string]any)
	if !ok {
		return false, nil
	}
	refused := translate.BadRequest("eager_input_streaming must be a boolean")
	eager, set := t["eager_input_streaming"]
	if _, isBool := eager.(bool); set && eager != nil && !isBool {
		return false, refused
	}
	var fn map[string]any
	if f := t["function"]; f != nil {
		if fn, ok = f.(map[string]any); !ok {
			return false, translate.BadRequest("a tool's function must be an object, got " + jsonvalue.JSONType(f))
		}
		if v, isBool := fn["eager_input_streaming"].(bool); fn["eager_input_streaming"] != nil && !isBool {
			return false, refused
		} else if eager == nil {
			return v, nil
		}
	}
	return eager == true, nil
}

// filterContextManagement keeps the context_management edits InvokeModel takes, adding the beta of each.
func filterContextManagement(req map[string]any, set map[string]bool) {
	cm, ok := req["context_management"].(map[string]any)
	if !ok {
		return
	}
	edits, ok := cm["edits"].([]any)
	if !ok {
		delete(req, "context_management")
		return
	}
	var retained []any
	for _, e := range jsonvalue.Maps(edits) {
		if typ, ok := e["type"].(string); ok && contextManagementEditBetas[typ] != "" {
			set[contextManagementEditBetas[typ]] = true
			retained = append(retained, e)
		}
	}
	if len(retained) == 0 {
		delete(req, "context_management")
		return
	}
	out := maps.Clone(cm)
	out["edits"] = retained
	req["context_management"] = out
}

func toolSearchUsed(tools []map[string]any) bool {
	return slices.ContainsFunc(tools, func(t map[string]any) bool {
		return t["type"] == "tool_search_tool_regex_20251119" || t["type"] == "tool_search_tool_bm25_20251119"
	})
}

// programmaticToolCalling is whether a tool (or its function) may be called from code execution.
func programmaticToolCalling(tools []map[string]any) bool {
	return slices.ContainsFunc(tools, func(t map[string]any) bool {
		return slices.Contains(jsonvalue.List(t["allowed_callers"]), any("code_execution_20250825")) ||
			slices.Contains(jsonvalue.List(jsonvalue.Map(t["function"])["allowed_callers"]), any("code_execution_20250825"))
	})
}

// inputExamples is whether a tool (or its function) carries input examples.
func inputExamples(tools []map[string]any) bool {
	return slices.ContainsFunc(tools, func(t map[string]any) bool {
		return len(jsonvalue.List(t["input_examples"])) > 0 || len(jsonvalue.List(jsonvalue.Map(t["function"])["input_examples"])) > 0
	})
}

// HeaderBetas is the anthropic-beta header InvokeModel is sent with, besides the anthropic_beta of
// the body: the client's betas Bedrock serves, under Bedrock's names and sorted, then those the
// model accepts as sent. "" when there are none.
func HeaderBetas(model string, header http.Header) string {
	c := modelCapabilities(model)
	var mapped, kept []string
	for _, v := range header.Values("Anthropic-Beta") {
		for b := range strings.SplitSeq(v, ",") {
			b = strings.TrimSpace(b)
			if c.perTurnControl && b == perTurnControlBeta {
				kept = append(kept, b)
			} else if m := bedrockBetas[b]; m != "" {
				mapped = append(mapped, m)
			}
		}
	}
	slices.Sort(mapped)
	var out []string
	for _, b := range append(mapped, kept...) {
		if !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return strings.Join(out, ",")
}
