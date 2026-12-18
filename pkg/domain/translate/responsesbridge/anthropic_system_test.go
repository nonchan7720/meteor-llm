package responsesbridge

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Ported from LiteLLM test_anthropic_chat_transformation.py (test_translate_system_message_* and
// test_transform_request_*_system_*): blank system text is dropped, everything else is kept as it
// was sent, cache_control included.
func TestRbTopLevelSystem(t *testing.T) {
	tests := []struct {
		name     string
		messages string
		want     string
	}{
		{"empty string content", `[{"role": "system", "content": ""}]`, `[]`},
		{"empty text blocks", `[{"role": "system", "content": [{"type": "text", "text": ""},
			{"type": "text", "text": "Valid content"}, {"type": "text", "text": ""}]}]`,
			`[{"type": "text", "text": "Valid content"}]`},
		{"whitespace string", `[{"role": "system", "content": "   "}]`, `[]`},
		{"whitespace control characters", `[{"role": "system", "content": "\n\t"}]`, `[]`},
		{"whitespace block", `[{"role": "system", "content": [{"type": "text", "text": "   "}]}]`, `[]`},
		{"whitespace blocks", `[{"role": "system", "content": [{"type": "text", "text": " \n"}, {"type": "text", "text": "\t"}]}]`, `[]`},
		{"keeps only non-whitespace blocks", `[{"role": "system", "content": "  "}, {"role": "system", "content": [
			{"type": "text", "text": " \n "}, {"type": "text", "text": "  Reply in French.  "}]}]`,
			`[{"type": "text", "text": "  Reply in French.  "}]`},
		{"non-string text is left for the provider to validate", `[{"role": "system", "content": [{"type": "text", "text": 123}]}]`,
			`[{"type": "text", "text": 123}]`},
		{"valid string", `[{"role": "system", "content": "You are a helpful assistant."}]`,
			`[{"type": "text", "text": "You are a helpful assistant."}]`},
		{"cache_control", `[{"role": "system", "content": [{"type": "text", "text": "Cached content", "cache_control": {"type": "ephemeral"}}]}]`,
			`[{"type": "text", "text": "Cached content", "cache_control": {"type": "ephemeral"}}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapper := rbTestDecode(t, `{"messages": `+tt.messages+`}`)
			raw, _ := pyvalue.Array(wrapper["messages"])
			var messages []map[string]any
			for _, m := range raw {
				msg, _ := pyvalue.Object(m)
				messages = append(messages, msg)
			}
			got := rbTopLevelSystem(messages)
			if got == nil {
				got = []any{}
			}
			rbTestEqualJSON(t, got, tt.want)
		})
	}
}

// test_transform_request_drops_whitespace_only_system_message, through the bridge: a blank system
// message leaves no system parameter.
func TestRbBlankSystemMessageIsDropped(t *testing.T) {
	body := rbTestRequest(t, `{"input": [{"role": "system", "content": "   "}, {"role": "user", "content": "Hello"}]}`, "claude-haiku-4-5")
	if _, has := body["system"]; has {
		t.Errorf("system = %v", body["system"])
	}
	rbTestEqualJSON(t, body["messages"], `[{"role": "user", "content": [{"type": "text", "text": "Hello"}]}]`)
}

// Ported from LiteLLM
// tests/unit/litellm_core_utils/prompt_templates/test_litellm_core_utils_prompt_templates_mid_conversation_system.py:
// the placement of mid-conversation system messages, on models that accept them (flagged) and on
// models that do not.
func TestRbPlaceMidConversationSystem(t *testing.T) {
	const audioOnly = `[{"type": "input_audio", "input_audio": {"data": "AAAA", "format": "wav"}}]`
	tests := []struct {
		name      string
		messages  string
		flagged   bool
		wantRoles string
		textsAt   int
		wantTexts string
	}{
		{"flagged: a run moves after the user turn that follows it", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"},
			{"role": "user", "content": "q2"}, {"role": "assistant", "content": "a2"}]`, true,
			`["user", "assistant", "user", "system", "assistant"]`, -1, ""},
		{"flagged: a system between two user turns goes after both", `[{"role": "user", "content": "q1"},
			{"role": "system", "content": "reminder"}, {"role": "user", "content": "q2"}]`, true,
			`["user", "user", "system"]`, -1, ""},
		{"flagged: a system after tool results stays", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": null, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": "{}"}}]},
			{"role": "tool", "tool_call_id": "c1", "content": "r"}, {"role": "system", "content": "reminder"},
			{"role": "assistant", "content": "a2"}]`, true,
			`["user", "assistant", "tool", "system", "assistant"]`, -1, ""},
		{"flagged: a system with no text is dropped", `[{"role": "user", "content": "q1"},
			{"role": "system", "content": ""}, {"role": "assistant", "content": "a1"}]`, true,
			`["user", "assistant"]`, -1, ""},
		{"unflagged: the client order is kept when no tool result follows", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"}, {"role": "user", "content": "q2"}]`, false,
			`["user", "assistant", "user", "user"]`, 2, `["` + rbConvertedSystemNote + `", "reminder"]`},
		{"no-op without later system messages (unflagged)", `[{"role": "user", "content": "q1"}, {"role": "assistant", "content": "a1"}]`, false,
			`["user", "assistant"]`, -1, ""},
		{"no-op without later system messages (flagged)", `[{"role": "user", "content": "q1"}, {"role": "assistant", "content": "a1"}]`, true,
			`["user", "assistant"]`, -1, ""},
		{"flagged: a run followed by an assistant turn is converted in place", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"},
			{"role": "assistant", "content": "a2"}, {"role": "user", "content": "q2"}]`, true,
			`["user", "assistant", "user", "assistant", "user"]`, 2, `["` + rbConvertedSystemNote + `", "reminder"]`},
		{"flagged: anchored on a preceding empty user turn (empty list)", `[{"role": "user", "content": []},
			{"role": "system", "content": "reminder"}, {"role": "assistant", "content": "a1"}, {"role": "user", "content": "q2"}]`, true,
			`["user", "system", "assistant", "user"]`, 1, `["reminder"]`},
		{"flagged: anchored on a preceding empty user turn (null)", `[{"role": "user", "content": null},
			{"role": "system", "content": "reminder"}, {"role": "assistant", "content": "a1"}, {"role": "user", "content": "q2"}]`, true,
			`["user", "system", "assistant", "user"]`, 1, `["reminder"]`},
		{"flagged: anchored on a following empty user turn (empty list)", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"}, {"role": "user", "content": []}]`, true,
			`["user", "assistant", "user", "system"]`, 3, `["reminder"]`},
		{"flagged: anchored on a following empty user turn (null)", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"}, {"role": "user", "content": null}]`, true,
			`["user", "assistant", "user", "system"]`, 3, `["reminder"]`},
		{"flagged: converted when the preceding user turn sends nothing", `[{"role": "user", "content": ` + audioOnly + `},
			{"role": "system", "content": "reminder"}, {"role": "assistant", "content": "a1"}, {"role": "user", "content": "q2"}]`, true,
			`["user", "user", "assistant", "user"]`, 1, `["` + rbConvertedSystemNote + `", "reminder"]`},
		{"flagged: converted when the following user turn sends nothing", `[{"role": "user", "content": "q1"},
			{"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"}, {"role": "user", "content": ` + audioOnly + `}]`, true,
			`["user", "assistant", "user", "user"]`, 2, `["` + rbConvertedSystemNote + `", "reminder"]`},
		{"flagged: kept behind a user turn merged with an empty one", `[{"role": "user", "content": "q1"},
			{"role": "user", "content": []}, {"role": "system", "content": "reminder"}, {"role": "assistant", "content": "a1"}]`, true,
			`["user", "user", "system", "assistant"]`, -1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			placed := rbPlaceMidConversationSystem(rbTestMessages(t, tt.messages), tt.flagged)
			var roles []any
			for _, m := range placed {
				roles = append(roles, m["role"])
			}
			rbTestEqualJSON(t, roles, tt.wantRoles)
			if tt.textsAt >= 0 {
				rbTestEqualJSON(t, rbTestTexts(t, placed[tt.textsAt]), tt.wantTexts)
			}
		})
	}
}

// test_flagged_placement_of_an_earlier_run_does_not_move_when_later_turns_are_appended
func TestRbMidConversationPlacementIsStable(t *testing.T) {
	turn := `{"role": "user", "content": "q1"}, {"role": "assistant", "content": "a1"}, {"role": "system", "content": "reminder"}`
	placedN := rbPlaceMidConversationSystem(rbTestMessages(t, `[`+turn+`]`), true)
	placedNext := rbPlaceMidConversationSystem(rbTestMessages(t, `[`+turn+`, {"role": "assistant", "content": "a2"}, {"role": "user", "content": "q2"}]`), true)
	if got, want := rbTestCanonical(t, placedNext[:len(placedN)]), rbTestCanonical(t, placedN); got != want {
		t.Errorf("earlier placement moved:\n%s\n%s", got, want)
	}
}

// test_unflagged_conversion_rebuilds_cache_control_on_the_converted_block and
// test_unflagged_conversion_drops_a_cache_control_that_is_not_ephemeral
func TestRbConvertedSystemCacheControl(t *testing.T) {
	tests := map[string]string{
		`{"type": "ephemeral", "ttl": "1h"}`: `{"type": "text", "text": "reminder", "cache_control": {"type": "ephemeral", "ttl": "1h"}}`,
		`{"type": "ephemeral", "ttl": "5m"}`: `{"type": "text", "text": "reminder", "cache_control": {"type": "ephemeral", "ttl": "5m"}}`,
		`{"type": "ephemeral", "ttl": "2h"}`: `{"type": "text", "text": "reminder", "cache_control": {"type": "ephemeral"}}`,
		`{"type": "persistent"}`:             `{"type": "text", "text": "reminder"}`,
	}
	for cacheControl, want := range tests {
		placed := rbPlaceMidConversationSystem(rbTestMessages(t, `[{"role": "user", "content": "q1"},
			{"role": "system", "content": "reminder", "cache_control": `+cacheControl+`}]`), false)
		content, _ := pyvalue.Array(placed[1]["content"])
		rbTestEqualJSON(t, content[1], want)
	}
}

func rbTestMessages(t *testing.T, s string) []map[string]any {
	t.Helper()
	raw, _ := pyvalue.Array(rbTestDecode(t, `{"m": `+s+`}`)["m"])
	messages := make([]map[string]any, 0, len(raw))
	for _, m := range raw {
		msg, _ := pyvalue.Object(m)
		messages = append(messages, msg)
	}
	return messages
}

func rbTestTexts(t *testing.T, msg map[string]any) []any {
	t.Helper()
	content, _ := pyvalue.Array(msg["content"])
	var texts []any
	for _, b := range content {
		block, _ := pyvalue.Object(b)
		texts = append(texts, block["text"])
	}
	return texts
}
