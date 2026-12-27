package anthropicbeta_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicbeta"
)

func TestMerge(t *testing.T) {
	t.Parallel()
	for want, values := range map[string][]string{
		"":        {"", " , "},
		"a,b,c":   {"c, a", "b,a"},
		"dep,new": {"new", "", " dep "},
	} {
		if got := anthropicbeta.Merge(values...); got != want {
			t.Errorf("Merge(%q) = %q, want %q", values, got, want)
		}
	}
}

func TestSupported(t *testing.T) {
	t.Parallel()
	betas := anthropicbeta.Split("effort-2025-11-24,client-1,message-threads-2026-08-12,context-1m-2025-08-07,effort-2025-11-24,mcp-servers-2025-12-04")
	if got := anthropicbeta.Join(anthropicbeta.Supported(anthropicbeta.Anthropic, betas)); got != "context-1m-2025-08-07,effort-2025-11-24,message-threads-2026-08-12" {
		t.Errorf("Anthropic takes %q", got)
	}
	if got := anthropicbeta.Join(anthropicbeta.Supported(anthropicbeta.BedrockConverse, betas)); got != "context-1m-2025-08-07,effort-2025-11-24" {
		t.Errorf("Converse takes %q", got)
	}
}

// Each feature of a Messages request brings its beta, as AnthropicMessagesConfig adds them.
func TestMessages(t *testing.T) {
	t.Parallel()
	const signed = `"messages":[{"role":"assistant","content":[{"type":"compaction","signature":"s"}]}]`
	for _, tt := range []struct{ name, body, want string }{
		{"nothing", `"messages":[{"role":"user","content":"hi"}]`, "mine"},
		{"thread", `"thread":{"type":"create"}`, "message-threads-2026-08-12,mine"},
		{"thread null", `"thread":null`, "mine"},
		{"compaction", `"compaction":{}`, "compact-2026-09-04,mine"},
		{"signed compaction", signed, "compact-2026-09-04,mine"},
		{"signed compaction in a thread continued", signed + `,"thread":{"type":"continue"}`, "message-threads-2026-08-12,mine"},
		{"edits", `"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}]}`, "compact-2026-01-12,context-management-2025-06-27,mine"},
		{"openai's compaction", `"context_management":[{"type":"compaction"}]`, "compact-2026-01-12,mine"},
		{"output_format", `"output_format":{"type":"json_schema"}`, "mine,structured-outputs-2025-11-13"},
		{"output_config format", `"output_config":{"format":{}}`, "mine,structured-outputs-2025-11-13"},
		{"output_config effort", `"output_config":{"effort":"low"}`, "mine"},
		{"fast", `"speed":"fast"`, "fast-mode-2026-02-01,mine"},
		{"safeguards", `"safeguards":{}`, "dangerous-tool-use-2026-09-03,mine"},
		{"a turn's control", `"messages":[{"role":"user","content":"a","output_config":{}}]`, "mine,per-turn-control-2026-07-01"},
		{"tools", `"tools":[{"type":"advisor_20260301"},{"type":"tool_search_tool_bm25_20251119"}]`, "advanced-tool-use-2025-11-20,advisor-tool-2026-03-01,mine"},
		{"thinking", `"thinking":{"type":"adaptive","display":"updates","block_binding":null}`, "mine,thinking-binding-controls-2026-08-01,thinking-display-updates-2026-08-18"},
		{"tool changes", `"messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_reference","tool_name":"x"}}]}]`, "mid-conversation-tool-changes-2026-07-01,mine"},
	} {
		dec := json.NewDecoder(strings.NewReader("{" + tt.body + "}"))
		dec.UseNumber()
		var body map[string]any
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		if got := anthropicbeta.Messages(body, []string{"mine"}); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}
