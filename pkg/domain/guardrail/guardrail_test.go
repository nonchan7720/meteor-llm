package guardrail_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func TestNewMode(t *testing.T) {
	t.Parallel()
	m, err := guardrail.NewMode([]string{"pre_call", " post_call"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m, guardrail.Mode{guardrail.PreCall, guardrail.PostCall}) {
		t.Fatalf("got %v", m)
	}
	if _, err := guardrail.NewMode([]string{"unknown_hook"}); err == nil {
		t.Fatal("expected an error for an unknown event hook")
	}
}

func TestShouldRun(t *testing.T) {
	t.Parallel()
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
			name:  "requested in the request's metadata",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{"metadata": map[string]any{"guardrails": []any{"g"}}}, nil),
			event: guardrail.PreCall,
			want:  true,
		},
		{
			name:  "the request's metadata and litellm_metadata together",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{"metadata": map[string]any{"guardrails": []any{"other"}}}, map[string]any{"guardrails": []any{"g"}}),
			event: guardrail.PreCall,
			want:  true,
		},
		{
			name:  "the body root wins over the metadata",
			base:  guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}},
			req:   newReq(map[string]any{"guardrails": []any{"other"}, "metadata": map[string]any{"guardrails": []any{"g"}}}, nil),
			event: guardrail.PreCall,
			want:  false,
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
	t.Parallel()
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

// The texts of tools are checked neither in a during_call nor with the latest message of the user alone.
func TestValidateToolScans(t *testing.T) {
	t.Parallel()
	events := []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall}
	for _, scans := range []guardrail.ToolScans{{Calls: true}, {Descriptions: true}} {
		b := guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}, Tools: scans}
		if err := b.Validate(events); err != nil {
			t.Errorf("%+v: %v", scans, err)
		}
		during, latest := b, b
		during.Mode, latest.Scope.LatestUser = events, true
		for _, b := range []guardrail.Base{during, latest} {
			if err := b.Validate(events); err == nil || !strings.Contains(err.Error(), "as_text is only supported by") {
				t.Errorf("%+v: %v", b, err)
			}
		}
	}
}

// A scope that leaves nothing to check is a mistake.
func TestValidateScope(t *testing.T) {
	t.Parallel()
	for scope, want := range map[guardrail.Scope]string{
		{}: "", {SkipSystem: true, SkipTool: true, LatestUser: true}: "", {OnlyToolResults: true, SkipSystem: true}: "",
		{OnlyToolResults: true, LatestUser: true}: "role filtering never scans tool results",
		{OnlyToolResults: true, SkipTool: true}:   "scan_only_tool_results and skip_tool_message_in_guardrail are enabled together",
	} {
		err := guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}, Scope: scope}.Validate([]guardrail.EventHook{guardrail.PreCall})
		if (err != nil) != (want != "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v", scope, err)
		}
	}
}

func TestValidateSupportedEventHooks(t *testing.T) {
	t.Parallel()
	b := guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.LoggingOnly}}
	if err := b.Validate([]guardrail.EventHook{guardrail.PreCall, guardrail.PostCall}); err == nil {
		t.Fatal("expected an error for an unsupported mode")
	}
	b.Mode = guardrail.Mode{guardrail.PreCall}
	if err := b.Validate([]guardrail.EventHook{guardrail.PreCall, guardrail.PostCall}); err != nil {
		t.Fatal(err)
	}
}
