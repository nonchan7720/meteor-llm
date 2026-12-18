package responsesbridge

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Anthropic betas a translated request may need.
const (
	betaStructuredOutputs = "structured-outputs-2025-11-13"
	betaWebFetch          = "web-fetch-2025-09-10"
	betaContextManagement = "context-management-2025-06-27"
	betaAdvisorTool       = "advisor-tool-2026-03-01"
)

// AnthropicBetas are the anthropic-beta values the Anthropic request body needs: a web fetch or
// memory tool, a structured output, an advisor tool. Each comes once, in that order.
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
	return betas
}
