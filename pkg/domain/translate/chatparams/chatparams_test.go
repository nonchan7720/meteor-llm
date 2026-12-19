package chatparams_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

func TestUnsupported(t *testing.T) {
	t.Parallel()
	supported := []string{"temperature", "max_tokens", "tools"}
	tests := []struct {
		name string
		chat map[string]any
		want string // the parameters named, in LiteLLM's order, or "" for none
	}{
		{"all supported", map[string]any{"temperature": 0.2, "max_tokens": 10}, ""},
		{"unvalidated", map[string]any{"user": "u", "stream": true, "stream_options": map[string]any{}}, ""},
		{"stream false and n 1 are defaults", map[string]any{"stream": false, "n": 1}, ""},
		{"null is unset", map[string]any{"top_p": nil}, ""},
		{"signature order", map[string]any{"thinking": map[string]any{}, "top_p": 0.5, "seed": 1}, "top_p, seed, thinking"},
		{"keyword arguments last", map[string]any{"service_tier": "auto", "stop": []any{"x"}}, "stop, service_tier"},
		{"unknown fields are not checked", map[string]any{"top_k": 5}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := chatparams.Unsupported("bedrock", "m", tt.chat, supported)
			if tt.want == "" {
				if got != "" {
					t.Fatalf("Unsupported = %q, want none", got)
				}
				return
			}
			if !strings.HasPrefix(got, "bedrock does not support the parameters "+tt.want+" on model m. ") ||
				!strings.HasSuffix(got, translate.DropParamsHint) {
				t.Fatalf("Unsupported = %q, want the list %s", got, tt.want)
			}
			if p := translatetest.Pythonisms(got); len(p) > 0 {
				t.Errorf("Unsupported says %q", p)
			}
		})
	}
}

func TestProviderSpecific(t *testing.T) {
	t.Parallel()
	chat := map[string]any{
		"top_k": 5, "temperature": 0.1, "metadata": map[string]any{}, "skip": nil, "extra": map[string]any{"a": 1},
		// LiteLLM's own keyword arguments
		"tags": []any{"a"}, "num_retries": 2, "fallbacks": []any{"m"}, "mock_response": "x", "timeout": 30,
		"api_base": "http://elsewhere", "_litellm_internal": true,
	}
	want := map[string]any{"top_k": 5, "extra": map[string]any{"a": 1}}
	if got := chatparams.ProviderSpecific(chat); !reflect.DeepEqual(got, want) {
		t.Fatalf("ProviderSpecific = %v, want %v", got, want)
	}
}
