package guardrail_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/hook"
)

func TestModeUnmarshal(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want []guardrail.EventHook
	}{
		{"string", `pre_call`, []guardrail.EventHook{guardrail.PreCall}},
		{"list", `[pre_call, post_call]`, []guardrail.EventHook{guardrail.PreCall, guardrail.PostCall}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := guardrail.ParseMode(tc.yaml)
			if err != nil {
				t.Fatal(err)
			}
			if len(m) != len(tc.want) {
				t.Fatalf("got %v, want %v", m, tc.want)
			}
			for i := range m {
				if m[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", m, tc.want)
				}
			}
		})
	}
	if _, err := guardrail.ParseMode(`unknown_hook`); err == nil {
		t.Fatal("expected an error for an unknown event hook")
	}
}

func TestShouldRun(t *testing.T) {
	newReq := func(body, meta map[string]any) *hook.Request {
		return &hook.Request{CallType: hook.CallTypeResponses, Body: body, Metadata: meta}
	}
	cases := []struct {
		name  string
		base  guardrail.Base
		req   *hook.Request
		event guardrail.EventHook
		want  bool
	}{
		{
			name:  "default_on runs on its event",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}, DefaultOn: true},
			req:   newReq(map[string]any{}, nil),
			event: guardrail.PreCall,
			want:  true,
		},
		{
			name:  "default_on does not run on another event",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}, DefaultOn: true},
			req:   newReq(map[string]any{}, nil),
			event: guardrail.PostCall,
			want:  false,
		},
		{
			name:  "not default_on and not requested",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{}, nil),
			event: guardrail.PreCall,
			want:  false,
		},
		{
			name:  "requested by name in metadata",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{}, map[string]any{"guardrails": []any{"g"}}),
			event: guardrail.PreCall,
			want:  true,
		},
		{
			name:  "requested with dynamic params",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall, guardrail.PostCall}},
			req:   newReq(map[string]any{}, map[string]any{"guardrails": []any{map[string]any{"g": map[string]any{"extra_body": map[string]any{"a": 1}}}}}),
			event: guardrail.PostCall,
			want:  true,
		},
		{
			name:  "requested in the body root wins over metadata",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{"guardrails": []any{"g"}}, map[string]any{"guardrails": []any{"other"}}),
			event: guardrail.PreCall,
			want:  true,
		},
		{
			name:  "another guardrail requested",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{}, map[string]any{"guardrails": []any{"other"}}),
			event: guardrail.PreCall,
			want:  false,
		},
		{
			name:  "no mode runs on every event when requested",
			base:  guardrail.Base{Name: "g"},
			req:   newReq(map[string]any{}, nil),
			event: guardrail.DuringCall,
			want:  true,
		},
		{
			name:  "logging_only does not need a request",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.LoggingOnly}},
			req:   newReq(map[string]any{}, nil),
			event: guardrail.LoggingOnly,
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.base.ShouldRun(tc.req, tc.event); got != tc.want {
				t.Fatalf("ShouldRun = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDynamicRequestBodyParams(t *testing.T) {
	base := guardrail.Base{Name: "g"}
	req := &hook.Request{Body: map[string]any{}, Metadata: map[string]any{"guardrails": []any{
		"other",
		map[string]any{"g": map[string]any{"extra_body": map[string]any{"success_threshold": 0.5}}},
	}}}
	got := base.DynamicRequestBodyParams(req)
	if got["success_threshold"] != 0.5 {
		t.Fatalf("got %v", got)
	}
	if got := (guardrail.Base{Name: "x"}).DynamicRequestBodyParams(req); len(got) != 0 {
		t.Fatalf("got %v, want empty", got)
	}
}

func TestValidateSupportedEventHooks(t *testing.T) {
	b := guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.LoggingOnly}}
	if err := b.Validate([]guardrail.EventHook{guardrail.PreCall, guardrail.PostCall}); err == nil {
		t.Fatal("expected an error for an unsupported mode")
	}
	b.Mode = guardrail.Mode{guardrail.PreCall}
	if err := b.Validate([]guardrail.EventHook{guardrail.PreCall, guardrail.PostCall}); err != nil {
		t.Fatal(err)
	}
}
