package responsesbridge

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicbeta"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Anthropic betas a translated request may need.
const (
	betaStructuredOutputs = "structured-outputs-2025-11-13"
	betaWebFetch          = "web-fetch-2025-09-10"
	betaCompact           = "compact-2026-01-12"
	betaContextManagement = "context-management-2025-06-27"
	betaAdvisorTool       = "advisor-tool-2026-03-01"
)

// AnthropicBetas are the anthropic-beta values the Anthropic request body needs: a web fetch or
// memory tool, the edits of a context_management, a structured output, an advisor tool, what a thinking
// asks for. Each comes once, in that order.
func AnthropicBetas(body map[string]any) []string {
	var betas []string
	add := func(b string) {
		if !slices.Contains(betas, b) {
			betas = append(betas, b)
		}
	}
	tools := jsonvalue.Maps(body["tools"])
	for _, t := range tools {
		typ, _ := t["type"].(string)
		switch {
		case strings.HasPrefix(typ, "web_fetch"):
			add(betaWebFetch)
		case strings.HasPrefix(typ, "memory"):
			add(betaContextManagement)
		}
	}
	// a list the bridge has not mapped is read as well
	edits, ok := jsonvalue.Array(body["context_management"])
	if !ok {
		edits, _ = jsonvalue.Array(jsonvalue.Map(body["context_management"])["edits"])
	}
	compacts := func(edit map[string]any) bool {
		return edit["type"] == anthropicmsg.CompactEdit || edit["type"] == "compaction"
	}
	if slices.ContainsFunc(jsonvalue.Maps(edits), compacts) {
		add(betaCompact)
	}
	if slices.ContainsFunc(jsonvalue.Maps(edits), func(edit map[string]any) bool { return !compacts(edit) }) {
		add(betaContextManagement)
	}
	oc, _ := body["output_config"].(map[string]any)
	if body["output_format"] != nil || oc["format"] != nil {
		add(betaStructuredOutputs)
	}
	for _, t := range tools {
		if t["type"] == "advisor_20260301" {
			add(betaAdvisorTool)
			break
		}
	}
	for _, b := range anthropicbeta.Thinking(body["thinking"]) {
		add(b)
	}
	return betas
}
