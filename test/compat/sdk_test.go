//go:build compat

package compat_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestSDK runs the official OpenAI and Anthropic Python SDKs (test/sdk) against both proxies: the
// SDKs must parse what each proxy answers, streams included, and raise the right errors.
func TestSDK(t *testing.T) {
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
		{litellm.name, litellm.url, litellm.upstream.srv.URL},
		{meteor.name, meteor.url, meteor.upstream.srv.URL},
	}
	cmd := exec.Command("uv", "run", "--frozen", "--project", filepath.Join("..", "sdk"), "pytest", "-q", "-rxXs", filepath.Join("..", "sdk"))
	cmd.Env = append(os.Environ(),
		"COMPAT_TARGETS="+write("targets.json", targets),
		"COMPAT_FIXTURES="+write("fixtures.json", fixtures),
		"COMPAT_MASTER_KEY="+masterKey,
		"COMPAT_CONTROL_PATH="+controlPath,
	)
	out, err := cmd.CombinedOutput()
	t.Logf("pytest:\n%s", out)
	if err != nil {
		t.Fatalf("SDK tests failed: %v", err)
	}
}
