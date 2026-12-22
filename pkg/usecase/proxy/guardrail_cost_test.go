package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// billed is a guardrail whose provider bills two contentPolicyUnits a run ($0.0003), and refuses a text
// with "bad" in it.
type billed struct{ base guardrail.Base }

func (b *billed) Base() *guardrail.Base { return &b.base }

func (b *billed) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"action": "NONE"},
		Detail: hook.GuardrailDetail{Region: "us-east-1", GuardrailUsage: map[string]int64{"contentPolicyUnits": 2}}})
	if strings.Contains(strings.Join(in.Texts, ""), "bad") {
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: hook.ClassHTTPException, Detail: "no"}
	}
	return in, nil
}

// What the guardrails of a call cost is charged with the call, answered or not: it is part of the
// logged cost and of the cost header, and has its own line in the breakdown.
func TestGuardrailCost(t *testing.T) {
	t.Parallel()
	answer := func(text string) string {
		return `{"id":"resp_1","object":"response","model":"gpt-4o","output":[{"type":"message","content":[{"type":"output_text","text":"` + text +
			`"}]}],"usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}`
	}
	for _, c := range []struct {
		name, input, output string
		mode                guardrail.EventHook
		cost                float64
		header, breakdown   string
	}{
		{"answered", "hi", "ok", guardrail.PreCall, 0.0038, "0.0038", `"original_cost":0.0035`},
		{"refused", "bad", "ok", guardrail.PreCall, 0.0003, "0", `{"guardrail_cost":0.0003,"total_cost":0.0003}`},
		{"answer refused", "hi", "bad", guardrail.PostCall, 0.0038, "0.0038", `"guardrail_cost":0.0003`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newCostEnvWith(t, []guardrail.Guardrail{&billed{guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{c.mode}}}})
			e.gw.reply = reply(200, "application/json", answer(c.output))
			w := httptest.NewRecorder()
			err := e.call(t.Context(), hook.CallTypeResponses, `{"model":"gpt","input":"`+c.input+`"}`, costHeader(), w)
			if (err != nil) != (c.name != "answered") {
				t.Fatal(err)
			}
			e.flush(t)
			if got := e.spent(t, projectA); !near(got, c.cost) {
				t.Errorf("spent %v", got)
			}
			if got := w.Header().Get("x-litellm-response-cost"); got != c.header {
				t.Errorf("cost header %q", got)
			}
			logged := append(e.rec.successes, e.rec.failures...)
			if len(logged) != 1 {
				t.Fatalf("%d logs", len(logged))
			}
			p := logged[0].Payload
			breakdown, _ := json.Marshal(p.CostBreakdown)
			if !near(p.ResponseCost, c.cost) || !strings.Contains(string(breakdown), c.breakdown) {
				t.Errorf("logged %v, %s", p.ResponseCost, breakdown)
			}
			if info := p.GuardrailInfo[0]; info.GuardrailCost == nil || *info.GuardrailCost != 0.0003 || *info.GuardrailCostByUnit["contentPolicyUnits"] != 0.0003 {
				t.Errorf("logged run %+v", info)
			}
		})
	}
}

// A logging_only guardrail checks every success after the client has its answer: nothing it refuses or
// masks changes the answer or what is logged of it, and what it cost is not the call's.
func TestLoggingOnlyGuardrail(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, input string
		base        guardrail.Base
		modes       string
	}{
		{"both", "hi", guardrail.Base{}, "pre_call:success post_call:guardrail_intervened"},
		{"request refused", "bad", guardrail.Base{}, "pre_call:guardrail_intervened"},
		{"goes on", "bad", guardrail.Base{LoggingOnlyContinue: true}, "pre_call:guardrail_intervened post_call:guardrail_intervened"},
		{"input", "hi", guardrail.Base{LoggingOnlyScope: "input"}, "pre_call:success"},
		{"output", "bad", guardrail.Base{LoggingOnlyScope: "output"}, "post_call:guardrail_intervened"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.base.Name, c.base.Mode = "l", guardrail.Mode{guardrail.LoggingOnly}
			e := newEnv(t, &billed{c.base})
			e.gw.reply = reply(200, "application/json", `{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"b"},{"type":"text","text":"ad"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
			w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude","max_tokens":5,"system":"bad","messages":[{"role":"user","content":"`+c.input+`"}]}`)
			if err != nil || !strings.Contains(w.Body.String(), `"ad"`) {
				t.Fatalf("%v: %s", err, w.Body)
			}
			e.flush(t)
			p := e.rec.successes[0].Payload
			var modes []string
			for _, info := range p.GuardrailInfo {
				modes = append(modes, info.GuardrailMode+":"+string(info.GuardrailStatus))
			}
			if got := strings.Join(modes, " "); got != c.modes {
				t.Errorf("runs %s, want %s", got, c.modes)
			}
			if p.ResponseCost != 0 || p.StatusFields.GuardrailStatus != hook.GuardrailNotRun {
				t.Errorf("cost %v, status %v", p.ResponseCost, p.StatusFields.GuardrailStatus)
			}
		})
	}
}

// The applied guardrails are those that ran, then every other the request names.
func TestAppliedGuardrails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, &billed{guardrail.Base{Name: "b", Mode: guardrail.Mode{guardrail.PreCall}}})
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"bad","guardrails":["post","b",{"d":{}}]}`)
	if got := w.Header().Get("x-litellm-applied-guardrails"); err == nil || got != "b,post" {
		t.Errorf("%v: applied %q", err, got)
	}
}
