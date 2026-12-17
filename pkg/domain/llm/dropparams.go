package llm

import (
	"regexp"
	"strings"
)

// DropParams is how a deployment treats the request parameters its provider has no equivalent for:
// a call that drops them is sent without them, any other is refused (LiteLLM's drop_params).
type DropParams struct {
	// Always drops them, whatever the call asks (litellm_settings.drop_params, LITELLM_DROP_PARAMS).
	Always bool
	// Default drops them when the call does not say (the deployment's litellm_params.drop_params).
	Default bool
	// NoAgentDefault keeps a coding agent's call from dropping them when it does not say
	// (litellm_settings.drop_params set to false).
	NoAgentDefault bool
}

// For is whether a call drops the parameters: requested is the call's own drop_params, nil when it
// sets none, and agent whether a coding agent made it. Coding agents send parameters of their own
// provider, so their calls drop them unless they, or the configuration, say otherwise.
func (p DropParams) For(requested *bool, agent bool) bool {
	switch {
	case p.Always:
		return true
	case requested != nil:
		return *requested
	case agent && !p.NoAgentDefault:
		return true
	}
	return p.Default
}

// codexUserAgent matches the User-Agent of the Codex clients (codex_cli_rs, codex-tui, codex exec, ...).
var codexUserAgent = regexp.MustCompile(`(?i)^codex[-_ /]`)

// IsCodingAgent is whether userAgent is one of the coding agents whose calls drop unsupported
// parameters by default: Claude Code, Codex and GitHub Copilot Chat.
func IsCodingAgent(userAgent string) bool {
	return strings.HasPrefix(userAgent, "claude-cli/") || strings.HasPrefix(userAgent, "claude-code/") ||
		codexUserAgent.MatchString(userAgent) || strings.HasPrefix(userAgent, "GitHubCopilotChat/")
}

// ParseFlag reads a configuration or request flag leniently: a boolean, 0 or 1, or a word such as
// "true", "yes", "on", "1" or "false", "no", "off", "0" in any case. ok is false for anything else.
func ParseFlag(v any) (value, ok bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case int:
		return v == 1, v == 0 || v == 1
	case float64:
		return v == 1, v == 0 || v == 1
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
	}
	return false, false
}
