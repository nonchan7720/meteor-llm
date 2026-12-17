package responsesbridge_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// A Claude model takes a continuation as a prefill when its deployment says so, else when its model
// map says it supports an assistant prefill (LiteLLM's deployment_takes_responses_prefill).
func TestTakesPrefill(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		model    string
		declared *bool
		want     bool
	}{
		{"anthropic/claude-sonnet-4-5", nil, true},
		{"bedrock/anthropic.claude-sonnet-4-5-20250929-v1:0", nil, true},
		{"anthropic/claude-sonnet-4-5", &no, false},
		{"openai/claude-proxy", &yes, true},
		{"openai/gpt-4o", &yes, false},
		{"openai/gpt-4o", nil, false},
	} {
		if got := responsesbridge.TakesPrefill(tt.model, tt.declared); got != tt.want {
			t.Errorf("%s (%v): %v, want %v", tt.model, tt.declared, got, tt.want)
		}
	}
}
