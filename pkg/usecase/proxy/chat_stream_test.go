package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
)

// The events of an OpenAI Chat Completions stream.
const (
	chatRole  = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n"
	chatText  = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}` + "\n\n"
	chatStop  = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	chatUsage = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"completion_tokens_details":{"reasoning_tokens":0}}}` + "\n\n"
	chatDone  = "data: [DONE]\n\n"
	chatError = `data: {"error":{"message":"slow down","type":"requests","param":"p","code":"rate_limit_exceeded","hint":1}}` + "\n\n"
	chatWhole = chatRole + chatText + chatStop + chatUsage + chatDone
)

type upstreamReply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)

func chatReply(events string) upstreamReply { return reply(200, "text/event-stream", events) }

// sentChunks are the chunks and errors of a Chat Completions stream, which [DONE] must end.
func sentChunks(t *testing.T, stream string) []map[string]any {
	t.Helper()
	before, ok := strings.CutSuffix(stream, chatDone)
	if !ok {
		t.Fatalf("not ended by [DONE]: %s", stream)
	}
	return events(t, before)
}

// said is the text of the chunks; modelsOf the models they name, each once in a row.
func said(chunks []map[string]any) string {
	var b strings.Builder
	for _, c := range chunks {
		for _, choice := range anys(c["choices"]) {
			s, _ := mapped(mapped(choice)["delta"])["content"].(string)
			b.WriteString(s)
		}
	}
	return b.String()
}

func modelsOf(chunks []map[string]any) string {
	var out []string
	for _, c := range chunks {
		if m, ok := c["model"].(string); ok && (len(out) == 0 || out[len(out)-1] != m) {
			out = append(out, m)
		}
	}
	return strings.Join(out, ",")
}

func anys(v any) []any            { a, _ := v.([]any); return a }
func mapped(v any) map[string]any { m, _ := v.(map[string]any); return m }
func streamBody(more string) string {
	return `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"stream":true` + more + `}`
}

// LiteLLM's router reads the first chunk of a Chat Completions stream before it answers: a stream that fails
// before is an attempt that failed, retried or sent to a fallback, each logged.
func TestChatStreamFailsFirst(t *testing.T) {
	t.Parallel()
	refused := reply(500, "application/json", `{"error":{"message":"down"}}`)
	for _, tc := range []struct {
		name, params      string
		replies           []upstreamReply
		retries, fallback string
		models            string
		failures          int
	}{
		{"retried", `,"num_retries":1`, []upstreamReply{chatReply(chatError), chatReply(chatWhole)}, "1", "0", "gpt", 1},
		{"fallback", `,"num_retries":0,"fallbacks":["gpt-b"]`, []upstreamReply{chatReply(chatUsage), chatReply(chatWhole)}, "0", "1", "gpt-b", 1},
		{"twice", `,"num_retries":2`, []upstreamReply{chatReply(chatError), chatReply(chatError), chatReply(chatWhole)}, "2", "0", "gpt", 2},
		// the attempts share a logging object, which logs no failure after that of a refusal
		{"after a refusal", `,"num_retries":2`, []upstreamReply{refused, chatReply(chatError), chatReply(chatWhole)}, "2", "0", "gpt", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCostEnv(t)
			e.gw.reply = replies(tc.replies...)
			w := httptest.NewRecorder()
			if err := e.call(t.Context(), hook.CallTypeCompletion, streamBody(tc.params), costHeader(), w); err != nil {
				t.Fatal(err)
			}
			got := sentChunks(t, w.Body.String())
			if said(got) != "Hello" || modelsOf(got) != tc.models {
				t.Errorf("answered %q of %s", said(got), modelsOf(got))
			}
			if h := w.Header(); h.Get("x-litellm-attempted-retries") != tc.retries || h.Get("x-litellm-attempted-fallbacks") != tc.fallback {
				t.Errorf("headers %v", h)
			}
			e.flush(t)
			if len(e.rec.failures) != tc.failures || len(e.rec.successes) != 1 || e.rec.successes[0].Payload.ResponseCost == 0 {
				t.Errorf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
		})
	}
}

// With no attempt left, a stream that failed before its first chunk is answered with a JSON error: the
// openai SDK's, with what the provider's error had besides OpenAI's fields.
func TestChatStreamFailsFirstUnserved(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	e.gw.reply = chatReply(chatError)
	w := httptest.NewRecorder()
	err := e.call(t.Context(), hook.CallTypeCompletion, streamBody(`,"num_retries":0`), costHeader(), w)
	if err == nil {
		t.Fatalf("answered %s", w.Body.String())
	}
	status, body := apierror.OpenAIBody(err)
	detail := mapped(body["error"])
	fields, _ := json.Marshal(detail["provider_specific_fields"])
	if status != http.StatusInternalServerError || detail["param"] != "p" || string(fields) != `{"code":"rate_limit_exceeded","hint":1}` {
		t.Errorf("answered %d %v", status, body)
	}
	h := w.Header()
	if h.Get("x-litellm-response-cost") != "0" || h.Get("x-litellm-response-cost-original") != "0.0" || h.Get("x-litellm-timeout") != "" {
		t.Errorf("headers %v", h)
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("logged %d failures", len(e.rec.failures))
	}
	if p := e.rec.failures[0].Payload; p.ErrorInformation.ErrorClass != "APIError" || p.ErrorInformation.ErrorCode != "rate_limit_exceeded" ||
		p.CostBreakdown == nil || p.ModelParameters["stream_options"] == nil {
		t.Errorf("logged %+v, breakdown %v, parameters %v", p.ErrorInformation, p.CostBreakdown, p.ModelParameters)
	}
}

// A stream that fails after its first chunk, before it generated anything, goes on with a fallback that
// answers anew: the headers stay the first stream's, the chunks name the first fallback that served, and the
// answer is logged without a cost, which the call's scopes are charged all the same.
func TestChatStreamReplaced(t *testing.T) {
	t.Parallel()
	const fallbacks = `,"num_retries":2,"stream_options":{"include_usage":true},"fallbacks":["gpt-b","custom"]`
	cut := chatReply(chatRole + chatError)
	for _, tc := range []struct {
		name     string
		replies  []upstreamReply
		models   string
		failures int
		// served logs the success; named is the model it is logged with
		served, named string
		// spent goes by the model the chunks name, or the deployment's own prices
		spent float64
	}{
		{"once", []upstreamReply{cut, chatReply(chatWhole)}, "gpt,gpt-b", 1, "gpt-b", "openai/gpt-4o-mini", 10*2.5e-06 + 5*1e-05},
		{"twice", []upstreamReply{cut, cut, chatReply(chatWhole)}, "gpt,gpt-b", 2, "custom", "openai/gpt-4o-mini", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCostEnv(t)
			e.gw.reply = replies(tc.replies...)
			w := httptest.NewRecorder()
			if err := e.call(t.Context(), hook.CallTypeCompletion, streamBody(fallbacks), costHeader(), w); err != nil {
				t.Fatal(err)
			}
			got := sentChunks(t, w.Body.String())
			if said(got) != "Hello" || modelsOf(got) != tc.models || strings.Contains(w.Body.String(), "slow down") {
				t.Errorf("answered %s", w.Body.String())
			}
			usage := mapped(got[len(got)-1]["usage"])
			if details := mapped(usage["completion_tokens_details"]); usage["cost"] != nil || details["video_tokens"] == nil {
				t.Errorf("usage %v", usage)
			}
			if h := w.Header(); h.Get("x-litellm-attempted-fallbacks") != "0" || h.Get("x-litellm-model-group") != "gpt" {
				t.Errorf("headers %v", h)
			}
			e.flush(t)
			if len(e.rec.failures) != tc.failures || len(e.rec.successes) != 1 {
				t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
			}
			p := e.rec.successes[0].Payload
			if p.ModelGroup != tc.served || string(p.HiddenParams.LiteLLMModelName) != tc.named || p.ResponseCost != 0 || p.TotalTokens != 15 {
				t.Errorf("logged %s of %s, $%v for %d tokens", p.HiddenParams.LiteLLMModelName, p.ModelGroup, p.ResponseCost, p.TotalTokens)
			}
			if got := e.spent(t, projectA); !near(got, tc.spent) {
				t.Errorf("spent %v, want %v", got, tc.spent)
			}
		})
	}
}

// A fallback that fails too ends the stream with the first failure; the refused one is logged with the
// breakdown of the stream that was cut.
func TestChatStreamReplacementFails(t *testing.T) {
	t.Parallel()
	e := newCostEnv(t)
	e.gw.reply = replies(chatReply(chatRole+chatError), reply(500, "application/json", `{"error":{"message":"down"}}`))
	w := httptest.NewRecorder()
	if err := e.call(t.Context(), hook.CallTypeCompletion, streamBody(`,"num_retries":0,"fallbacks":["gpt-b"]`), costHeader(), w); err != nil {
		t.Fatal(err)
	}
	got := sentChunks(t, w.Body.String())
	if detail := mapped(got[len(got)-1]["error"]); len(got) != 2 || detail["message"] != "slow down" || detail["code"] != "500" ||
		mapped(detail["provider_specific_fields"])["code"] != "rate_limit_exceeded" {
		t.Errorf("answered %s", w.Body.String())
	}
	e.flush(t)
	if len(e.rec.failures) != 2 || len(e.rec.successes) != 0 {
		t.Fatalf("logged %d failures, %d successes", len(e.rec.failures), len(e.rec.successes))
	}
	if cut, refused := e.rec.failures[0].Payload, e.rec.failures[1].Payload; refused.ModelGroup != "gpt-b" || refused.ResponseCost != 0 ||
		refused.CostBreakdown == nil || *refused.CostBreakdown != *cut.CostBreakdown {
		t.Errorf("logged %+v of %s after %+v", refused.CostBreakdown, refused.ModelGroup, cut.CostBreakdown)
	}
}

// Once it generated something, a stream that fails is not replaced: it ends with the error.
func TestChatStreamFailsAfterText(t *testing.T) {
	t.Parallel()
	for name, tail := range map[string]string{"error": chatError, "closed early": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newCostEnv(t)
			e.gw.reply = chatReply(chatRole + chatText + tail)
			w := httptest.NewRecorder()
			if err := e.call(t.Context(), hook.CallTypeCompletion, streamBody(`,"num_retries":0,"fallbacks":["custom"]`), costHeader(), w); err != nil {
				t.Fatal(err)
			}
			got := sentChunks(t, w.Body.String())
			if said(got) != "Hello" || got[len(got)-1]["error"] == nil || len(e.gw.reqs) != 1 {
				t.Errorf("answered %s after %d calls", w.Body.String(), len(e.gw.reqs))
			}
		})
	}
}

// An error of Azure's in a stream answers the client as the exception LiteLLM maps it to, which a retry
// does not serve; it is logged as the openai SDK raised it.
func TestAzureChatStreamError(t *testing.T) {
	t.Parallel()
	azure := llm.NewDeployments([]llm.Deployment{{
		ModelName: "gpt", ID: "azure-dep", Provider: llm.ProviderAzure, UpstreamModel: "gpt-4o",
		APIBase: "https://a.example", APIKey: "k", Azure: llm.Azure{APIVersion: "2025-04-01-preview"},
	}})
	for _, tc := range []struct {
		event  string
		status int
		typ    string
		fields string
	}{
		{`{"error":{"message":"no","type":"x","code":"content_policy_violation","innererror":{"code":"R"}}}`, 400, "x",
			`{"azure_error":{"code":"content_policy_violation","innererror":{"code":"R"},"message":"no","type":"x"},"code":"content_policy_violation","inner_error":{"code":"R"},"innererror":{"code":"R"}}`},
		{`{"error":{"message":"long","type":"invalid_request_error","code":"context_length_exceeded"}}`, 400, "invalid_request_error", `{"code":"context_length_exceeded"}`},
		{`{"error":{"message":"DeploymentNotFound","code":null}}`, 404, "invalid_request_error", `null`},
		{`{"error":{"message":"boom","type":"server_error","code":"503"}}`, 500, "internal_server_error", `null`},
	} {
		e := newEnvOf(t, azure)
		e.gw.reply = chatReply("data: " + tc.event + "\n\n")
		_, err := e.create(t, hook.CallTypeCompletion, streamBody(`,"num_retries":0`))
		status, body := apierror.OpenAIBody(err)
		detail := mapped(body["error"])
		if fields, _ := json.Marshal(detail["provider_specific_fields"]); status != tc.status || detail["type"] != tc.typ || string(fields) != tc.fields {
			t.Errorf("%s: answered %d %v", tc.event, status, body)
		}
		e.flush(t)
		if len(e.rec.failures) != 1 || e.rec.failures[0].Payload.ErrorInformation.ErrorClass != "APIError" {
			t.Errorf("%s: logged %v", tc.event, payloads(e.rec.failures))
		}
	}
}

func payloads(logs []*callback.LogEvent) []*callback.StandardLoggingPayload {
	out := make([]*callback.StandardLoggingPayload, len(logs))
	for i, l := range logs {
		out[i] = l.Payload
	}
	return out
}
