package llm_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func TestParseFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in       any
		want, ok bool
	}{
		{true, true, true},
		{false, false, true},
		{"true", true, true},
		{" Yes ", true, true},
		{"on", true, true},
		{"1", true, true},
		{"off", false, true},
		{"N", false, true},
		{float64(1), true, true},
		{float64(0), false, true},
		{1, true, true},
		{float64(2), false, false},
		{"maybe", false, false},
		{nil, false, false},
		{map[string]any{}, false, false},
	} {
		got, ok := llm.ParseFlag(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseFlag(%#v) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestIsCodingAgent(t *testing.T) {
	t.Parallel()
	for ua, want := range map[string]bool{
		"claude-cli/2.1.0 (external, cli)": true,
		"claude-code/2.1.0":                true,
		"codex_cli_rs/0.50.0 (Linux)":      true,
		"Codex-TUI/1.0":                    true,
		"codex exec":                       true,
		"GitHubCopilotChat/0.30.0":         true,
		"codexfoo/1.0":                     false,
		"OpenAI/Python 1.0":                false,
		"anthropic-sdk-go/1.0":             false,
		"":                                 false,
	} {
		if got := llm.IsCodingAgent(ua); got != want {
			t.Errorf("IsCodingAgent(%q) = %v, want %v", ua, got, want)
		}
	}
}

func TestDropParamsFor(t *testing.T) {
	t.Parallel()
	on, off := true, false
	for _, tc := range []struct {
		name      string
		policy    llm.DropParams
		requested *bool
		agent     bool
		want      bool
	}{
		{"nothing set", llm.DropParams{}, nil, false, false},
		{"deployment default", llm.DropParams{Default: true}, nil, false, true},
		{"call overrides the deployment", llm.DropParams{Default: true}, &off, false, false},
		{"call asks for it", llm.DropParams{}, &on, false, true},
		{"always wins over the call", llm.DropParams{Always: true}, &off, false, true},
		{"coding agent", llm.DropParams{}, nil, true, true},
		{"coding agent over the deployment", llm.DropParams{Default: false}, nil, true, true},
		{"coding agent that says no", llm.DropParams{}, &off, true, false},
		{"coding agent turned off", llm.DropParams{NoAgentDefault: true}, nil, true, false},
		{"coding agent turned off, deployment on", llm.DropParams{NoAgentDefault: true, Default: true}, nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.For(tc.requested, tc.agent); got != tc.want {
				t.Errorf("For = %v, want %v", got, tc.want)
			}
		})
	}
}
