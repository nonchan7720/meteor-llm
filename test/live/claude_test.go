//go:build live && unix

package live

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestClaudeCode runs a task that needs Claude Code's tools over several turns. Claude Code calls
// the Messages API, which meteor-llm bridges to the free model's Responses API; it authenticates
// with the virtual key in x-api-key (ANTHROPIC_API_KEY), as the Claude Agent SDK does.
func TestClaudeCode(t *testing.T) {
	needPool(t)
	// the npm package's bin is a stub its install script replaces with the native binary; with
	// install scripts off (.npmrc), its wrapper finds the native binary of this platform and runs it
	wrapper, err := filepath.Abs("claude/node_modules/@anthropic-ai/claude-code/cli-wrapper.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatalf("Claude Code is not installed (npm ci in test/live/claude; mise run test:live does it): %v", err)
	}
	attempt(t, func() error {
		home, work := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(work, "secret.txt"), []byte("pineapple\n"), 0o600); err != nil {
			return err
		}
		mark := logs.mark()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		// a few built-in tools keep the request small for a free model; they run without a prompt
		cmd := exec.CommandContext(ctx, "node", wrapper, "--print", "--output-format", "json",
			"--model", modelName, "--tools", "Bash,Read,Write", "--allowedTools", "Bash,Read,Write",
			"--setting-sources", "", "--no-session-persistence",
			"Read the file secret.txt in the current directory, then create answer.txt whose only content is the word in secret.txt in upper case. Finally reply with: claude-tool-ok")
		cmd.Dir = work
		cmd.Env = append(claudeEnv(),
			"HOME="+home, "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"),
			"ANTHROPIC_BASE_URL="+meteorURL, "ANTHROPIC_API_KEY="+virtualKey,
			// the small model Claude Code uses for side calls is the same free model
			"ANTHROPIC_DEFAULT_HAIKU_MODEL="+modelName, "ANTHROPIC_SMALL_FAST_MODEL="+modelName,
			// no update checks, telemetry or error reports to Anthropic
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1")
		// a grandchild holding the output open must not keep Output waiting past the deadline
		cmd.WaitDelay = 10 * time.Second
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("claude --print: %w\n%s\n%s", err, tail(out), tail([]byte(stderr.String())))
		}
		var result struct {
			IsError bool   `json:"is_error"`
			Result  string `json:"result"`
		}
		if err := json.Unmarshal(out, &result); err != nil {
			return fmt.Errorf("claude --print output: %w\n%s", err, tail(out))
		}
		answer, err := os.ReadFile(filepath.Join(work, "answer.txt"))
		if err != nil || strings.TrimSpace(string(answer)) != "PINEAPPLE" {
			return fmt.Errorf("answer.txt %q (%v)\n%s", answer, err, tail(out))
		}
		if result.IsError || !strings.Contains(result.Result, "claude-tool-ok") {
			return fmt.Errorf("final reply %q (is_error %v)\n%s", result.Result, result.IsError, tail(out))
		}
		return checkLogged(mark, "anthropic_messages")
	})
}

// claudeEnv is the environment without what configures Claude Code (ANTHROPIC_*, CLAUDE*): when the
// tests run inside Claude Code, its own credentials and settings would take the place of the test's.
func claudeEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ANTHROPIC_") && !strings.HasPrefix(kv, "CLAUDE") {
			env = append(env, kv)
		}
	}
	return env
}
