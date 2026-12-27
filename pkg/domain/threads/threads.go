// Package threads keeps one key from another's Anthropic message threads, as LiteLLM's
// MessageThreadOwnership hook does (proxy/hooks/message_thread_ownership.py): Anthropic answers whoever
// holds the provider's key, so the proxy remembers which of its callers each message was made for.
package threads

// Continues is continues_message_thread: whether thread is a well-formed {"type": "continue", ...}.
func Continues(thread any) bool {
	m, ok := thread.(map[string]any)
	if !ok || m["type"] != "continue" {
		return false
	}
	if id, set := m["previous_message_id"]; set {
		_, ok = id.(string)
	}
	return ok
}
