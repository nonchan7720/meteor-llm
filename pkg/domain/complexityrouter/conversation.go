package complexityrouter

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// Surface is the API a request came in on.
type Surface int

// The surfaces a complexity router serves.
const (
	SurfaceChat Surface = iota
	SurfaceResponses
	SurfaceMessages
)

// Request is a client's call to the router's model group.
type Request struct {
	Surface Surface
	// Body is the request body.
	Body map[string]any
	// UserAgent is the client's User-Agent (the metadata.user_agent LiteLLM's proxy records).
	UserAgent string
	// RequestClass is the client's x-claude-code-request-class header, "" for none.
	RequestClass string
}

// The reminder blocks a coding agent adds to a user turn, which the router reads the turn without
// (harness_context's marker pairs).
var (
	systemReminderMarkers = [][2]string{{"<system-reminder>", "</system-reminder>"}}
	codexMarkers          = append(slices.Clone(systemReminderMarkers),
		[2]string{"<environment_context>", "</environment_context>"},
		[2]string{"<recommended_plugins>", "</recommended_plugins>"},
		[2]string{"<user_instructions>", "</user_instructions>"},
		[2]string{"<environments_instructions>", "</environments_instructions>"},
		[2]string{"# agents.md instructions for ", "</instructions>"})
	opencodeMarkers = append(slices.Clone(systemReminderMarkers),
		[2]string{"<task_result>", "</task_result>"},
		[2]string{"<subagent ", "</subagent>"})
)

// markers are the reminder blocks of the request's client: the config's, else Codex's or opencode's
// by the user agent, else Claude Code's <system-reminder>.
func (c *Config) markers(req Request) [][2]string {
	switch ua := req.UserAgent; {
	case c.ReminderMarkers != nil:
		return c.ReminderMarkers
	case isCodexUserAgent(ua):
		return codexMarkers
	case strings.HasPrefix(strings.ToLower(ua), "opencode/"):
		return opencodeMarkers
	}
	return systemReminderMarkers
}

// isCodexUserAgent matches Codex's user agents (^codex[-_ /], case-insensitive).
func isCodexUserAgent(ua string) bool {
	lower := strings.ToLower(ua)
	return len(lower) > 5 && strings.HasPrefix(lower, "codex") && strings.ContainsRune("-_ /", rune(lower[5]))
}

// isClaudeCode matches Claude Code's user agents, whose system prompt is its environment and is not
// quoted to the classifier.
func isClaudeCode(ua string) bool {
	return strings.HasPrefix(ua, "claude-cli/") || strings.HasPrefix(ua, "claude-code/")
}

// messages are the request's conversation as Chat Completions messages (resolve_structured_messages):
// a chat or Messages call's messages as they are, a Responses call's instructions and input
// converted. nil when there are none.
func messages(req Request) []map[string]any {
	if list, ok := req.Body["messages"].([]any); ok && len(list) > 0 {
		return objects(list)
	}
	if req.Surface != SurfaceResponses {
		return nil
	}
	switch req.Body["input"].(type) {
	case string, []any:
	default:
		return nil
	}
	return responsesbridge.ChatMessages(req.Body)
}

func objects(list []any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		} else {
			out = append(out, map[string]any{})
		}
	}
	return out
}

// messageText flattens a message's content: a string as it is, the text parts of a list joined by
// spaces and stripped (_message_text).
func messageText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, p := range c {
			if m, ok := p.(map[string]any); ok && m["type"] == "text" {
				parts = append(parts, pyStr(m["text"], ""))
			}
		}
		return trimPySpace(strings.Join(parts, " "))
	}
	return ""
}

// pyStr is a text field of a part as LiteLLM's join reads it: its string, or def when it is absent.
func pyStr(v any, def string) string {
	switch v := v.(type) {
	case nil:
		return def
	case string:
		return v
	}
	return fmt.Sprint(v)
}

// humanText is what a human wrote in a message's content: its text without the complete reminder
// blocks (_human_text).
func humanText(content any, markers [][2]string) string {
	return stripMarked(messageText(content), markers)
}

// stripMarked is text without its complete marked blocks, as one stripped line of the text around
// them (strip_marked_blocks). Markers match in ASCII lowercase; an unclosed open marker ends the
// scan for its pair.
func stripMarked(text string, markers [][2]string) string {
	runes := []rune(text)
	lowered := make([]rune, len(runes))
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		lowered[i] = r
	}
	var spans [][2]int
	for _, pair := range markers {
		open, closing := []rune(pair[0]), []rune(pair[1])
		cursor := 0
		for {
			start := indexRunes(lowered, open, cursor)
			if start < 0 {
				break
			}
			end := indexRunes(lowered, closing, start+len(open))
			if end < 0 {
				break
			}
			cursor = end + len(closing)
			spans = append(spans, [2]int{start, cursor})
		}
	}
	if spans == nil {
		return trimPySpace(text)
	}
	slices.SortFunc(spans, func(a, b [2]int) int {
		if a[0] != b[0] {
			return a[0] - b[0]
		}
		return a[1] - b[1]
	})
	var kept []string
	from := 0
	for _, s := range spans {
		if s[0] > from {
			if k := trimPySpace(string(runes[from:s[0]])); k != "" {
				kept = append(kept, k)
			}
		}
		from = max(from, s[1])
	}
	if from < len(runes) {
		if k := trimPySpace(string(runes[from:])); k != "" {
			kept = append(kept, k)
		}
	}
	return strings.Join(kept, " ")
}

func indexRunes(s, sub []rune, from int) int {
	for i := from; i+len(sub) <= len(s); i++ {
		if slices.Equal(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// currentAsk is the newest user turn with human text, "" when there is none.
func currentAsk(msgs []map[string]any, markers [][2]string) string {
	for _, m := range slices.Backward(msgs) {
		if m["role"] == "user" {
			if t := humanText(m["content"], markers); t != "" {
				return t
			}
		}
	}
	return ""
}

// newestAsk is the human text of the newest user turn, "" when it carries only plumbing: escalation
// and housekeeping read it, not an older ask.
func newestAsk(msgs []map[string]any, markers [][2]string) string {
	for _, m := range slices.Backward(msgs) {
		if m["role"] == "user" {
			return humanText(m["content"], markers)
		}
	}
	return ""
}

// systemPrompt is the text of the newest system message with any, unstripped.
func systemPrompt(msgs []map[string]any) (string, bool) {
	for _, m := range slices.Backward(msgs) {
		if m["role"] == "system" {
			if t := messageText(m["content"]); t != "" {
				return t, true
			}
		}
	}
	return "", false
}

// continuing is whether the conversation was underway: no messages, or an assistant turn.
func continuing(msgs []map[string]any) bool {
	if len(msgs) == 0 {
		return true
	}
	for _, m := range msgs {
		if m["role"] == "assistant" {
			return true
		}
	}
	return false
}

// turn is a quoted turn of the conversation.
type turn struct{ role, text string }

// contextTurns are the turns eligible as the classifier's context, newest first: user turns (and
// assistant ones when they are included) with human text.
func (c *Config) contextTurns(msgs []map[string]any, markers [][2]string) []turn {
	var out []turn
	for _, m := range slices.Backward(msgs) {
		role, ok := m["role"].(string)
		if !ok || (role != "user" && (role != "assistant" || !c.ContextAssistantTurns)) {
			continue
		}
		if t := humanText(m["content"], markers); t != "" {
			out = append(out, turn{role, t})
		}
	}
	return out
}

// priorTurns are up to ContextWindow turns other than the ask, oldest first, within the budget
// (_extract_prior_turns).
func (c *Config) priorTurns(msgs []map[string]any, ask string, markers [][2]string) []turn {
	if c.ContextWindow <= 0 || len(msgs) == 0 {
		return nil
	}
	var prior []turn
	for _, t := range c.contextTurns(msgs, markers) {
		if len(prior) == c.ContextWindow {
			break
		}
		if t.text != ask {
			prior = append(prior, t)
		}
	}
	if c.ContextPerTurnChars > 0 {
		for i := range prior {
			prior[i].text = truncate(prior[i].text, c.ContextPerTurnChars)
		}
	}
	prior = turnsWithinBudget(prior, c.ContextBudgetChars)
	slices.Reverse(prior)
	return prior
}

// minQuotedTurnChars is the shortest cut of a turn worth quoting.
const minQuotedTurnChars = 120

// turnsWithinBudget are the newest-first turns that fit budgetChars whole, and the next one cut to
// the rest when that leaves room for a sentence (_turns_within_budget).
func turnsWithinBudget(turns []turn, budgetChars int) []turn {
	spent, n := 0, 0
	for _, t := range turns {
		if spent+runeLen(t.text) > budgetChars {
			break
		}
		spent += runeLen(t.text)
		n++
	}
	cut := budgetChars - spent - len(truncationMarker)
	if n == len(turns) || cut < minQuotedTurnChars {
		return turns[:n]
	}
	return append(turns[:n:n], turn{turns[n].role, truncate(turns[n].text, cut)})
}

// estimatedTokens is the conversation's size: per message, the characters of its strings (text
// parts and tool results) divided by 4 (_estimated_conversation_tokens).
func estimatedTokens(msgs []map[string]any) int {
	total := 0
	for _, m := range msgs {
		total += textChars(m["content"]) / 4
	}
	return total
}

func textChars(v any) int {
	switch v := v.(type) {
	case string:
		return runeLen(v)
	case []any:
		n := 0
		for _, e := range v {
			n += textChars(e)
		}
		return n
	case map[string]any:
		switch v["type"] {
		case "text":
			return textChars(v["text"])
		case "tool_result":
			return textChars(v["content"])
		}
	}
	return 0
}

// payload is the state the classifier is asked about (_classifier_context_payload): the caller's
// system prompt, the prior turns, the conversation's size and the ask. history is the untruncated
// ask, which the prior turns are told apart from.
func (c *Config) payload(prompt string, system *string, history string, msgs []map[string]any, markers [][2]string) string {
	contextEnabled := len(msgs) > 0 && c.ContextWindow > 0
	var prior []turn
	if contextEnabled {
		prior = c.priorTurns(msgs, history, markers)
	}
	var lines []string
	if system != nil && *system != "" {
		lines = append(lines, "\nCaller system prompt, quoted as task context:", *system)
	}
	if len(prior) > 0 {
		lines = append(lines, "\nRecent conversation (context only, do not classify these):")
		for i, t := range prior {
			if c.ContextAssistantTurns {
				lines = append(lines, fmt.Sprintf("[%d] %s: %s", i+1, t.role, t.text))
			} else {
				lines = append(lines, fmt.Sprintf("[%d] %s", i+1, t.text))
			}
		}
	}
	if contextEnabled && len(c.contextTurns(msgs, markers)) > 1 {
		lines = append(lines, fmt.Sprintf("\nConversation so far: ~%d tokens across the request", estimatedTokens(msgs)))
	}
	lines = append(lines, "\nClassify this message:\n"+prompt)
	return strings.Join(lines, "\n")
}

// encryptedTask is whether the ask is a Responses agent_message whose task is encrypted, which Jev
// cannot read (_encrypted_classifier_task).
func encryptedTask(req Request, markers [][2]string) bool {
	items, ok := req.Body["input"].([]any)
	if !ok || truthy(req.Body["messages"]) {
		return false
	}
	for _, it := range items {
		if _, ok := it.(map[string]any); !ok {
			return false
		}
	}
	for _, it := range slices.Backward(items) {
		item := it.(map[string]any)
		if currentAsk(responsesbridge.ChatMessages(map[string]any{"input": []any{item}}), markers) == "" {
			continue
		}
		parts, ok := item["content"].([]any)
		if item["type"] != "agent_message" || !ok {
			return false
		}
		for _, p := range parts {
			if m, ok := p.(map[string]any); ok && m["type"] == "encrypted_content" && truthy(m["encrypted_content"]) {
				return true
			}
		}
		return false
	}
	return false
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case float64:
		return v != 0
	case int:
		return v != 0
	}
	return true
}
