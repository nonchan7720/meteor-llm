package counttokens

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func status(err error) int {
	var e *hook.HTTPError
	if !errors.As(err, &e) {
		return 0
	}
	return e.StatusCode
}

func detail(err error) string {
	var e *hook.HTTPError
	if !errors.As(err, &e) {
		return ""
	}
	msg, _ := e.MessageAndFields()
	return msg
}

// TestValidate: messages are required (truthy) and, with tools, must be lists of objects.
func TestValidate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		body, err string
	}{
		{`{"messages":[{"role":"user","content":"hi"}]}`, ""},
		{`{"messages":[{"role":"user","content":"hi"}],"tools":null}`, ""},
		{`{}`, "messages parameter is required"},
		{`{"messages":[]}`, "messages parameter is required"},
		{`{"messages":"hi"}`, "messages: Input should be a valid list"},
		{`{"messages":["hi"]}`, "messages.0: Input should be a valid dictionary"},
		{`{"messages":[{}],"tools":{"a":1}}`, "tools: Input should be a valid list"},
		{`{"messages":[{}],"tools":[1]}`, "tools.0: Input should be a valid dictionary"},
	} {
		err := Validate(decode(t, tt.body))
		switch {
		case tt.err == "" && err != nil:
			t.Errorf("%s: %v", tt.body, err)
		case tt.err != "" && (err == nil || detail(err) != tt.err || status(err) != http.StatusBadRequest):
			t.Errorf("%s: %v, want 400 %q", tt.body, err, tt.err)
		}
	}
}

// TestBuild: only the counted fields are sent, leading system messages are lifted into system, image_url blocks
// become Anthropic blocks, a Claude tool's custom.defer_loading is hoisted, and the betas are merged.
func TestBuild(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, model, body, want, betas string
	}{
		{
			name:  "fields",
			model: "claude-x",
			body:  `{"model":"alias","max_tokens":9,"stream":true,"temperature":1,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"auto"}}`,
			want:  `{"model":"claude-x","messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"auto"}}`,
			betas: "token-counting-2024-11-01",
		},
		{
			name:  "system-lift",
			model: "claude-x",
			body: `{"system":"Be brief","messages":[{"role":"system","content":"one","cache_control":{"type":"ephemeral","ttl":"2h"}},` +
				`{"role":"system","content":[{"type":"text","text":"two"},{"type":"text","text":""}]},{"role":"user","content":"hi"}]}`,
			want: `{"model":"claude-x","system":[{"type":"text","text":"Be brief"},{"type":"text","text":"one","cache_control":{"type":"ephemeral"}},` +
				`{"type":"text","text":"two"}],"messages":[{"role":"user","content":"hi"}]}`,
			betas: "token-counting-2024-11-01",
		},
		{
			name:  "images",
			model: "claude-x",
			body: `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}},` +
				`{"type":"tool_result","tool_use_id":"t","content":[{"type":"image_url","image_url":"data:application/pdf;base64,BBB"}]}]}]}`,
			want: `{"model":"claude-x","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}},` +
				`{"type":"tool_result","tool_use_id":"t","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"BBB"}}]}]}]}`,
			betas: "token-counting-2024-11-01",
		},
		{
			name:  "tool-custom-claude",
			model: "claude-x",
			body:  `{"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a","custom":{"defer_loading":true,"x":1}},{"name":"b","custom":{"x":1}}]}`,
			want: `{"model":"claude-x","messages":[{"role":"user","content":"hi"}],` +
				`"tools":[{"name":"a","defer_loading":true,"custom":{"x":1}},{"name":"b","custom":{"x":1}}]}`,
			betas: "token-counting-2024-11-01",
		},
		{
			name:  "tool-custom-other",
			model: "other",
			body:  `{"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a","custom":{"defer_loading":true}}]}`,
			want:  `{"model":"other","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a","custom":{"defer_loading":true}}]}`,
			betas: "token-counting-2024-11-01",
		},
		{
			name:  "context-management-and-thinking",
			model: "claude-x",
			body: `{"messages":[{"role":"user","content":"hi"}],"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_thinking_20251015"}]},` +
				`"thinking":{"type":"enabled","budget_tokens":2048,"display":"updates"}}`,
			want: `{"model":"claude-x","messages":[{"role":"user","content":"hi"}],` +
				`"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_thinking_20251015"}]},` +
				`"thinking":{"type":"enabled","budget_tokens":2048,"display":"updates"}}`,
			betas: "compact-2026-01-12,context-management-2025-06-27,thinking-display-updates-2026-08-18,token-counting-2024-11-01",
		},
		{
			name:  "context-management-no-edits",
			model: "claude-x",
			body:  `{"messages":[{"role":"user","content":"hi"}],"context_management":{"edits":[]}}`,
			want:  `{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`,
			betas: "token-counting-2024-11-01",
		},
	} {
		got, err := Build(decode(t, tt.body), Options{Model: tt.model})
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		b, _ := json.Marshal(got.Body)
		w, _ := json.Marshal(decode(t, tt.want))
		if string(b) != string(w) {
			t.Errorf("%s: body\n%s\nwant\n%s", tt.name, b, w)
		}
		if got.Betas != tt.betas {
			t.Errorf("%s: betas %q, want %q", tt.name, got.Betas, tt.betas)
		}
	}
}

// TestBuildRefused: what LiteLLM refuses before or inside its counter is refused with its status.
func TestBuildRefused(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		body   string
		status int
	}{
		{`{"messages":[{"content":"hi"}]}`, http.StatusBadRequest},
		{`{"messages":[{"role":"user"}]}`, http.StatusBadRequest},
		{`{"messages":[{"role":"user","content":[{"type":"text","text":5}]}]}`, http.StatusBadRequest},
		{`{"system":[{"type":"text","text":3}],"messages":[{"role":"user","content":"hi"}]}`, http.StatusBadRequest},
		{`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"https://example.com/a.png"}]}]}`, http.StatusBadRequest},
		{`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"notadataurl"}]}]}`, http.StatusInternalServerError},
		{`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":1}}]}]}`, http.StatusInternalServerError},
	} {
		_, err := Build(decode(t, tt.body), Options{Model: "claude-x"})
		if got := status(err); got != tt.status {
			t.Errorf("%s: %v (%d), want %d", tt.body, err, got, tt.status)
		}
	}
}

// TestAnswer: input_tokens is read as pydantic's lax int, context_management is answered when not null, and
// the count's source is added; anything else fails 500.
func TestAnswer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ reply, want string }{
		{`{"input_tokens":10,"extra":1}`, `{"input_tokens":10,"litellm_count_source":"provider"}`},
		{`{}`, `{"input_tokens":0,"litellm_count_source":"provider"}`},
		{`{"input_tokens":" 8.00 "}`, `{"input_tokens":8,"litellm_count_source":"provider"}`},
		{`{"input_tokens":7.0}`, `{"input_tokens":7,"litellm_count_source":"provider"}`},
		{`{"input_tokens":true}`, `{"input_tokens":1,"litellm_count_source":"provider"}`},
		{`{"input_tokens":3,"context_management":null}`, `{"input_tokens":3,"litellm_count_source":"provider"}`},
		{
			`{"input_tokens":3,"context_management":{"original_input_tokens":5}}`,
			`{"input_tokens":3,"context_management":{"original_input_tokens":5},"litellm_count_source":"provider"}`,
		},
		{`{"input_tokens":7.5}`, ""},
		{`{"input_tokens":null}`, ""},
		{`{"input_tokens":"x"}`, ""},
		{`[1]`, ""},
		{`not json`, ""},
		{`null`, ""},
	} {
		got, err := Answer([]byte(tt.reply))
		switch {
		case tt.want == "" && status(err) != http.StatusInternalServerError:
			t.Errorf("%s: %s %v, want a 500", tt.reply, got, err)
		case tt.want != "" && (err != nil || string(got) != tt.want):
			t.Errorf("%s: %s %v, want %s", tt.reply, got, err, tt.want)
		}
	}
}

// TestErrorBody: an Anthropic error body is passed on, any other message is wrapped in one typed by the status,
// and the client's x-request-id is the request_id.
func TestErrorBody(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		status            int
		message, id, want string
	}{
		{
			http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, "req-1",
			`{"error":{"message":"slow down","type":"rate_limit_error"},"request_id":"req-1","type":"error"}`,
		},
		{
			http.StatusServiceUnavailable, "down", "",
			`{"error":{"message":"down","type":"api_error"},"type":"error"}`,
		},
		{
			529, `{"message":"busy"}`, "",
			`{"error":{"message":"busy","type":"overloaded_error"},"type":"error"}`,
		},
		{
			http.StatusBadRequest, "messages parameter is required", "r",
			`{"error":{"message":"messages parameter is required","type":"invalid_request_error"},"request_id":"r","type":"error"}`,
		},
	} {
		got, err := ErrorBody(tt.status, tt.message, tt.id)
		if err != nil {
			t.Errorf("%d %s: %v", tt.status, tt.message, err)
			continue
		}
		b, _ := json.Marshal(decode(t, string(got)))
		if string(b) != tt.want {
			t.Errorf("%d %s: %s, want %s", tt.status, tt.message, b, tt.want)
		}
	}
	for status, want := range map[int]string{
		400: "invalid_request_error", 401: "authentication_error", 403: "permission_error", 404: "not_found_error",
		413: "request_too_large", 429: "rate_limit_error", 500: "api_error", 529: "overloaded_error", 418: "api_error",
	} {
		if got := ErrorType(status); got != want {
			t.Errorf("ErrorType(%d) = %s, want %s", status, got, want)
		}
	}
}
