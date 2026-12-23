package counttokens

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/tokenizer"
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

// TestValidate: a model and messages are required (truthy), the model a text, messages and tools lists of objects.
func TestValidate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		body, err string
	}{
		{`{"model":"m","messages":[{"role":"user","content":"hi"}]}`, ""},
		{`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":null}`, ""},
		{`{}`, "model parameter is required"},
		{`{"model":null,"messages":[]}`, "model parameter is required"},
		{`{"model":""}`, "model parameter is required"},
		{`{"model":"m"}`, "messages parameter is required"},
		{`{"model":5}`, "messages parameter is required"},
		{`{"model":5,"messages":"hi","tools":"x"}`, "model: Input should be a valid string"},
		{`{"model":"m","messages":[]}`, "messages parameter is required"},
		{`{"model":"m","messages":"hi"}`, "messages: Input should be a valid list"},
		{`{"model":"m","messages":["hi"]}`, "messages.0: Input should be a valid dictionary"},
		{`{"model":"m","messages":[{}],"tools":{"a":1}}`, "tools: Input should be a valid list"},
		{`{"model":"m","messages":[{}],"tools":[1]}`, "tools.0: Input should be a valid dictionary"},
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
		drop                           bool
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
			name:  "options-and-custom-dropped",
			model: "claude-opus-4-7",
			drop:  true,
			body: `{"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a","custom":{"defer_loading":true,"x":1}},{"name":"b","custom":5}],` +
				`"thinking":{"type":"enabled","budget_tokens":"x","display":"updates"}}`,
			want: `{"model":"claude-opus-4-7","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a","defer_loading":true},{"name":"b"}],` +
				`"thinking":{"type":"adaptive","display":"updates"}}`,
			betas: "thinking-display-updates-2026-08-18,token-counting-2024-11-01",
		},
		{
			name:  "options-of-an-older-model",
			model: "claude-sonnet-4-5",
			body:  `{"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","display":"updates"},"output_config":{"effort":"medium"}}`,
			want: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],` +
				`"thinking":{"type":"enabled","budget_tokens":2048}}`,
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
		got, err := Build(decode(t, tt.body), Options{Model: tt.model, Drop: tt.drop})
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

// golden is what LiteLLM makes of a model's count options and answers for a model it has no deployment of
// (testdata/gen/gen.py).
type golden struct {
	Options []struct {
		Model   string         `json:"model"`
		Options map[string]any `json:"options"`
		Drop    bool           `json:"drop"`
		Want    map[string]any `json:"want"`
		Error   string         `json:"error"`
	} `json:"options"`
	Estimates []struct {
		Request json.RawMessage `json:"request"`
		Status  int             `json:"status"`
		Answer  map[string]any  `json:"answer"`
	} `json:"estimates"`
}

func readGolden(t *testing.T) (g golden) {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCountOptionsMatchLiteLLM(t *testing.T) {
	t.Parallel()
	for _, tt := range readGolden(t).Options {
		name := fmt.Sprintf("%s %v drop=%v", tt.Model, tt.Options, tt.Drop)
		got, err := countOptions(tt.Options, tt.Model, tt.Drop)
		if tt.Error != "" {
			if status, message, _, _ := hook.Describe(err); status != http.StatusBadRequest || message != tt.Error {
				t.Errorf("%s: error %v, want %s", name, err, tt.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(tt.Want)
		if string(g) != string(w) {
			t.Errorf("%s:\n%s\nwant\n%s", name, g, w)
		}
	}
}

// TestEstimateMatchesLiteLLM: the local estimate of a model without a deployment. What it leaves out is a count
// LiteLLM makes otherwise, listed in uncounted: by the model's name, or by a part of the request.
func TestEstimateMatchesLiteLLM(t *testing.T) {
	t.Parallel()
	uncounted := []string{
		`"claude-opus-4-8"`, `"claude-haiku-4-5-20251001"`, `"claude-fable-latest"`, // Claude's tokenizer
		`"deepseek-chat"`, `"x/deepseek-v3.2"`, `"llama-3-8b"`, `"replicate/openai/gpt-4o"`, // others'
		`"moonshotai.kimi-k3"`, `"xai/grok-4.3"`, `"qwen3.5-9b"`, `"grok-4.1-fast"`, // tokens the model or its template adds
		`"x/y"`, `"gpt-4o"`, // a compaction block, for a model whose API the name does not tell
		`"detail": "high"`,                                                        // an image fetched for its size
		`"application/pdf"`,                                                       // the pages of a PDF
		`"clear_tool_uses_20250919"`, `"compact_20260112"`, `"compact_threshold"`, // edits LiteLLM runs
	}
	counter := tokens.NewCounter(tokenizer.Cl100k).WithO200k(tokenizer.O200k)
	left := map[string]bool{}
	for _, tt := range readGolden(t).Estimates {
		var body map[string]any
		if err := json.Unmarshal(tt.Request, &body); err != nil {
			t.Fatal(err)
		}
		err := Validate(body)
		var got []byte
		if err == nil {
			got, err = Estimate(tt.Request, counter)
		}
		if errors.Is(err, tokens.ErrOtherCount) {
			i := slices.IndexFunc(uncounted, func(s string) bool { return strings.Contains(string(tt.Request), s) })
			if i < 0 {
				t.Errorf("%s: not counted, want %v", tt.Request, tt.Answer)
				continue
			}
			left[uncounted[i]] = true
			continue
		}
		if err != nil {
			status, message, _, _ := hook.Describe(err)
			if status != tt.Status {
				t.Errorf("%s: %d %s, want %d %v", tt.Request, status, message, tt.Status, tt.Answer)
				continue
			}
			if strings.HasSuffix(message, ".text: expected a string, got number") {
				// messageschat's own wording (its testdata/messages.golden.json)
				continue
			}
			if got, err = ErrorBody(status, message, ""); err != nil {
				t.Fatal(err)
			}
		} else if tt.Status != http.StatusOK {
			t.Errorf("%s: %s, want %d %v", tt.Request, got, tt.Status, tt.Answer)
			continue
		}
		w, _ := json.Marshal(tt.Answer)
		if g, _ := json.Marshal(decode(t, string(got))); string(g) != string(w) {
			t.Errorf("%.300s: %s, want %s", tt.Request, g, w)
		}
	}
	if len(left) != len(uncounted) {
		t.Errorf("left out %v, want one of each of %v", left, uncounted)
	}
}
