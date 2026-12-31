//go:build live && unix

package live

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// codexConfig points the Codex CLI at meteor-llm. freellmpool's Responses API takes function tools
// only, so Codex's web search and sub-agents (non-function tools) are off. Its plugins are off too:
// Codex clones their catalog into CODEX_HOME in the background, and may still write there when the test
// removes the directory.
const codexConfig = `model = %q
model_provider = "meteor"
approval_policy = "never"
sandbox_mode = "workspace-write"
web_search = "disabled"

[agents]
enabled = false

[features]
plugins = false

[model_providers.meteor]
name = "meteor-llm"
base_url = "%s/v1"
env_key = "METEOR_API_KEY"
wire_api = "responses"
`

// TestCodex runs a task that needs Codex's shell tool over several turns (with this provider Codex
// offers exec_command and no apply_patch, so the file is written through the shell).
func TestCodex(t *testing.T) {
	needPool(t)
	bin, err := filepath.Abs("codex/node_modules/.bin/codex")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("the Codex CLI is not installed (npm ci in test/live/codex; mise run test:live does it): %v", err)
	}
	attempt(t, func() error {
		home, work := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "config.toml"), fmt.Appendf(nil, codexConfig, modelName, meteorURL), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(work, "secret.txt"), []byte("pineapple\n"), 0o600); err != nil {
			return err
		}
		mark := logs.mark()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		last := filepath.Join(home, "last-message.txt")
		cmd := exec.CommandContext(ctx, bin, "exec", "--skip-git-repo-check", "--output-last-message", last,
			"Read the file secret.txt in the current directory, then create answer.txt whose only content is the word in secret.txt in upper case. Finally reply with: codex-tool-ok")
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "CODEX_HOME="+home, "METEOR_API_KEY="+virtualKey)
		// a grandchild holding the output open must not keep CombinedOutput waiting past the deadline
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("codex exec: %w\n%s", err, tail(out))
		}
		answer, err := os.ReadFile(filepath.Join(work, "answer.txt"))
		if err != nil || strings.TrimSpace(string(answer)) != "PINEAPPLE" {
			return fmt.Errorf("answer.txt %q (%v)\n%s", answer, err, tail(out))
		}
		// the combined output echoes the prompt, which holds the word: read the final reply alone
		reply, err := os.ReadFile(last)
		if err != nil || !strings.Contains(string(reply), "codex-tool-ok") {
			return fmt.Errorf("final reply %q (%v)\n%s", reply, err, tail(out))
		}
		return checkLogged(mark, "aresponses")
	})
}

func tail(out []byte) string {
	if len(out) > 3000 {
		return "..." + string(out[len(out)-3000:])
	}
	return string(out)
}
