package guardrail_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

type fakeGuardrail struct {
	base guardrail.Base
	fn   func(guardrail.Inputs) (guardrail.Inputs, error)
}

func (f *fakeGuardrail) Base() *guardrail.Base { return &f.base }

func (f *fakeGuardrail) ApplyGuardrail(_ context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	return f.fn(in)
}

func TestApplyRecordsInformation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		fn           func(guardrail.Inputs) (guardrail.Inputs, error)
		wantStatus   hook.GuardrailStatus
		wantResponse any
		wantErr      bool
	}{
		{"allow", func(in guardrail.Inputs) (guardrail.Inputs, error) { return in, nil }, hook.GuardrailSuccess, "allow", false},
		{"mask", func(in guardrail.Inputs) (guardrail.Inputs, error) {
			return guardrail.Inputs{Texts: []string{"***"}}, nil
		}, hook.GuardrailSuccess, "mask", false},
		{"block", func(guardrail.Inputs) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: map[string]any{"error": "Violated guardrail policy"}}
		}, hook.GuardrailIntervened, "Violated guardrail policy", true},
		{"passthrough block", func(guardrail.Inputs) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, &hook.ModifyResponseError{Message: "blocked"}
		}, hook.GuardrailIntervened, "blocked", true},
		{"failure", func(guardrail.Inputs) (guardrail.Inputs, error) {
			return guardrail.Inputs{}, errors.New("connection refused")
		}, hook.GuardrailFailedToRespond, "connection refused", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := &fakeGuardrail{base: guardrail.Base{Name: "g", Provider: "fake", Mode: guardrail.Mode{guardrail.PreCall}}, fn: tc.fn}
			req := &hook.Request{Body: map[string]any{}}
			_, err := guardrail.Apply(context.Background(), g, guardrail.Inputs{Texts: []string{"hello"}}, req, guardrail.InputRequest, guardrail.PreCall)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if len(req.GuardrailInformation) != 1 {
				t.Fatalf("GuardrailInformation = %v", req.GuardrailInformation)
			}
			info := req.GuardrailInformation[0]
			if info.GuardrailName != "g" || info.GuardrailProvider != nil || info.GuardrailMode != "pre_call" {
				t.Fatalf("info = %+v", info)
			}
			if info.GuardrailStatus != tc.wantStatus || info.GuardrailResponse != tc.wantResponse {
				t.Fatalf("status = %v response = %v", info.GuardrailStatus, info.GuardrailResponse)
			}
			if len(req.AppliedGuardrails) != 1 || req.AppliedGuardrails[0] != "g" {
				t.Fatalf("AppliedGuardrails = %v", req.AppliedGuardrails)
			}
		})
	}
}

func TestParamsDecode(t *testing.T) {
	t.Parallel()
	var p struct {
		Threshold float64 `json:"threshold"`
	}
	if err := (guardrail.Params{"threshold": 0.5}).Decode(&p); err != nil || p.Threshold != 0.5 {
		t.Fatalf("threshold = %v, err = %v", p.Threshold, err)
	}
}

func TestRecordNativeResponse(t *testing.T) {
	t.Parallel()
	g := &nativeGuardrail{base: guardrail.Base{Name: "g"}}
	req := &hook.Request{Body: map[string]any{}}
	if _, err := guardrail.Apply(context.Background(), g, guardrail.Inputs{Texts: []string{"x"}}, req, guardrail.InputRequest, guardrail.PreCall); err != nil {
		t.Fatal(err)
	}
	got, ok := req.GuardrailInformation[0].GuardrailResponse.(map[string]any)
	if !ok || got["action"] != "NONE" {
		t.Fatalf("GuardrailResponse = %#v", req.GuardrailInformation[0].GuardrailResponse)
	}
}

type nativeGuardrail struct{ base guardrail.Base }

func (n *nativeGuardrail) Base() *guardrail.Base { return &n.base }

func (n *nativeGuardrail) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	guardrail.Record(ctx, guardrail.Finding{Response: map[string]any{"action": "NONE"}})
	return in, nil
}

// A log must not carry what the guardrail was asked to check: a masked run would otherwise keep the
// text it masked (LiteLLM leaves guardrail_request out and redacts matched spans).
func TestApplyKeepsCheckedTextOutOfTheLog(t *testing.T) {
	t.Parallel()
	g := &fakeGuardrail{base: guardrail.Base{Name: "g"}, fn: func(guardrail.Inputs) (guardrail.Inputs, error) {
		return guardrail.Inputs{Texts: []string{"call [PHONE]"}}, nil
	}}
	native := &recordingGuardrail{base: guardrail.Base{Name: "n"}, native: map[string]any{
		"action":        "GUARDRAIL_INTERVENED",
		"secret_fields": map[string]any{"raw_headers": map[string]any{"authorization": "Bearer sk-x"}},
		"assessments": []any{map[string]any{"sensitiveInformationPolicy": map[string]any{
			"piiEntities": []any{map[string]any{"type": "PHONE", "match": "090-1234-5678", "action": "ANONYMIZED"}},
			"regexes":     []any{map[string]any{"name": "id", "regex": "\\d+", "match": "090-1234-5678"}},
		}}},
	}}
	for _, g := range []guardrail.Guardrail{g, native} {
		req := &hook.Request{Body: map[string]any{}}
		if _, err := guardrail.Apply(context.Background(), g, guardrail.Inputs{Texts: []string{"call 090-1234-5678"}}, req, guardrail.InputRequest, guardrail.PreCall); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(req.GuardrailInformation)
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"090-1234-5678", "guardrail_request", "secret_fields", "sk-x", `\\d+`} {
			if strings.Contains(string(b), leak) {
				t.Errorf("%s: the log carries %q: %s", g.Base().Name, leak, b)
			}
		}
	}
}

// What Bedrock's automated reasoning says of a text, in its own words, quotes it.
func TestRedact(t *testing.T) {
	t.Parallel()
	const said = "Zoe is 42"
	b, _ := json.Marshal(guardrail.Redact(map[string]any{"automatedReasoningPolicy": map[string]any{"findings": []any{map[string]any{"valid": map[string]any{
		"translation": map[string]any{"confidence": 0.9, "premises": []any{map[string]any{"logic": "age(Zoe)=42", "naturalLanguage": said}},
			"untranslatedPremises": []any{map[string]any{"text": said}}, "untranslatedClaims": []any{map[string]any{"text": said}}},
		"supportingRules": []any{map[string]any{"identifier": "r1"}}}}}}}))
	if got := string(b); strings.Contains(got, "Zoe") || !strings.Contains(got, `"r1"`) || !strings.Contains(got, "0.9") {
		t.Errorf("redacted %s", got)
	}
}

type recordingGuardrail struct {
	base   guardrail.Base
	native map[string]any
}

func (r *recordingGuardrail) Base() *guardrail.Base { return &r.base }

func (r *recordingGuardrail) ApplyGuardrail(ctx context.Context, in guardrail.Inputs, _ *hook.Request, _ guardrail.InputType) (guardrail.Inputs, error) {
	guardrail.Record(ctx, guardrail.Finding{Response: r.native})
	return in, nil
}
