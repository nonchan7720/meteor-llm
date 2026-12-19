//go:build compat

package compat_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// TestSDK runs the official OpenAI and Anthropic Python SDKs (test/sdk) against both proxies: the
// SDKs must parse what each proxy answers, streams included, and raise the right errors.
func TestSDK(t *testing.T) {
	pr := mainPair(t)
	fixtures := map[string]reply{
		"openai_text":               jsonReply(openAIText),
		"openai_function_call":      jsonReply(openAIFunctionCall),
		"openai_stream":             streamReply(openAIStream),
		"openai_stream_function":    streamReply(openAIStreamFunctionCall),
		"openai_error_400":          errorReply(400, openAIError400, nil),
		"anthropic_text":            jsonReply(anthropicText),
		"anthropic_tool_use":        jsonReply(anthropicToolUse),
		"anthropic_stream":          streamReply(anthropicStream),
		"anthropic_stream_tool_use": streamReply(anthropicStreamToolUse),
		"anthropic_error_400":       errorReply(400, anthropicError400, nil),
		"anthropic_error_429":       errorReply(429, anthropicError429, map[string]string{"retry-after": "0"}),
		"anthropic_count_tokens":    jsonReply(`{"input_tokens":10}`),
		"bedrock_stream":            {Status: 200, ContentType: eventStreamType, Body: anthropicStream},
		"bedrock_stream_tool_use":   {Status: 200, ContentType: eventStreamType, Body: anthropicStreamToolUse},
		"bedrock_error_400":         errorReply(400, bedrockError400, bedrockErrorType("ValidationException")),
		"bedrock_error_429":         errorReply(429, `{"message":"Too many requests, please wait before trying again."}`, bedrockErrorType("ThrottlingException")),
	}
	dir := t.TempDir()
	write := func(name string, v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	type target struct {
		Name     string `json:"name"`
		URL      string `json:"url"`
		Upstream string `json:"upstream"`
	}
	targets := []target{
		// the SDK tests know a proxy by its kind (their known differences)
		{pr.litellm.kind(), pr.litellm.url, pr.litellm.upstream.srv.URL},
		{pr.meteor.kind(), pr.meteor.url, pr.meteor.upstream.srv.URL},
	}
	project := filepath.Join("..", "sdk")
	// the environment first, so that the two runs below do not both make it
	if out, err := exec.Command("uv", "sync", "--frozen", "--project", project).CombinedOutput(); err != nil {
		t.Fatalf("uv sync: %v\n%s", err, out)
	}
	fixturesPath := write("fixtures.json", fixtures)
	// a pytest for each target, both at once: each target has its own upstream
	paths := make([]string, len(targets))
	for i, tg := range targets {
		paths[i] = write(fmt.Sprintf("targets-%d.json", i), []target{tg})
	}
	outs := make([][]byte, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i := range targets {
		wg.Go(func() {
			cmd := exec.Command("uv", "run", "--frozen", "--project", project, "pytest", "-q", "-rxXs", project)
			cmd.Env = append(os.Environ(),
				"COMPAT_TARGETS="+paths[i],
				"COMPAT_FIXTURES="+fixturesPath,
				"COMPAT_MASTER_KEY="+masterKey,
				"COMPAT_CONTROL_PATH="+controlPath,
			)
			outs[i], errs[i] = cmd.CombinedOutput()
		})
	}
	wg.Wait()
	for i, tg := range targets {
		t.Logf("pytest (%s):\n%s", tg.Name, outs[i])
		if errs[i] != nil {
			t.Errorf("SDK tests failed on %s: %v", tg.Name, errs[i])
		}
	}
}
