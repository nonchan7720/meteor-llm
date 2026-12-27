package spend

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/secret"
)

// The headers a client names its session with, as LiteLLM's get_chain_id_from_headers reads them.
var (
	// genericSessionHeader is x-<vendor>-session-id (Claude Code's x-claude-code-session-id, ...).
	genericSessionHeader = regexp.MustCompile(`(?i)^x-.+-session-id$`)
	// sessionValue is what such a header holds: an id, not anything else the header might mean.
	sessionValue = regexp.MustCompile(`^[a-zA-Z0-9_\-]{8,}$`)
	// codexUserAgent matches the Codex clients, which name their session without an x- prefix.
	codexUserAgent = regexp.MustCompile(`(?i)^codex[-_ /]`)
	// groupValue is what a queue's message group takes (SQS: 1 to 128 printable ASCII characters).
	groupValue = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)
)

var (
	explicitSessionHeaders = []string{"x-litellm-trace-id", "x-litellm-session-id"}
	codexSessionHeaders    = []string{"session-id", "session_id", "thread-id", "conversation_id"}
)

// SessionOf is the session the client names in its headers, as LiteLLM's get_chain_id_from_headers
// reads it, first first: x-litellm-trace-id, x-litellm-session-id, any x-<vendor>-session-id
// (Claude Code's x-claude-code-session-id), Codex's session-id or thread-id (from Codex only), and
// x-session-id (opencode). Empty for none, or for one a queue's message group cannot hold (more
// than 128 characters, or other than printable ASCII) or that holds a credential, which is not to be
// kept in the queue. Of several x-<vendor>-session-id headers,
// the first by name.
func SessionOf(h http.Header) string {
	get := func(name string) string { return h.Get(name) }
	for _, name := range explicitSessionHeaders {
		if v := get(name); v != "" {
			return group(v)
		}
	}
	var names []string
	for name := range h {
		lower := strings.ToLower(name)
		if !slices.Contains(explicitSessionHeaders, lower) && genericSessionHeader.MatchString(lower) {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	for _, name := range names {
		if v := get(name); sessionValue.MatchString(v) {
			return group(v)
		}
	}
	if codexUserAgent.MatchString(get("User-Agent")) {
		for _, name := range codexSessionHeaders {
			if v := sessionHeader(h, name); sessionValue.MatchString(v) {
				return group(v)
			}
		}
	}
	if v := get("x-session-id"); sessionValue.MatchString(v) {
		return group(v)
	}
	return ""
}

// sessionHeader is the header's value, its name as written (session_id is no canonical name).
func sessionHeader(h http.Header, name string) string {
	if v := h.Get(name); v != "" {
		return v
	}
	for k, vs := range h {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}

func group(v string) string {
	if !groupValue.MatchString(v) || secret.In(v) {
		return ""
	}
	return v
}
