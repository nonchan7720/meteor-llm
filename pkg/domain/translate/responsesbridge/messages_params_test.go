package responsesbridge_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// TestCheckMessagesParams: the parameters an Anthropic model does not take are refused, or taken out with
// drop_params (get_requested_anthropic_messages_optional_param).
func TestCheckMessagesParams(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		model   string
		body    map[string]any
		refused string
		dropped []string
	}{
		{"claude-sonnet-4-5", map[string]any{"temperature": 0.5, "top_p": 0.9, "top_k": 5}, "", nil},
		{"claude-sonnet-4-5", map[string]any{"speed": "fast"}, "claude-sonnet-4-5 does not support speed='fast'. ", []string{"speed"}},
		{"claude-opus-4-8", map[string]any{"speed": "fast", "temperature": 1.0}, "", nil},
		{"anthropic/claude-opus-4-8", map[string]any{"speed": "fast"}, "anthropic/claude-opus-4-8 does not support speed='fast'. ", []string{"speed"}},
		{"claude-opus-4-8", map[string]any{"temperature": 0.5, "top_k": 5},
			"claude-opus-4-8 does not support temperature=0.5. Only temperature=1 is supported. ", []string{"temperature", "top_k"}},
		{"claude-opus-4-8", map[string]any{"temperature": 1, "top_p": 0.9}, "claude-opus-4-8 does not support top_p=0.9. ", []string{"top_p"}},
	} {
		body := maps.Clone(tt.body)
		_, err := responsesbridge.CheckMessagesParams(tt.model, body, false)
		he, _ := errors.AsType[*hook.HTTPError](err)
		if (err != nil) != (tt.refused != "") || he != nil && (he.Class != "UnsupportedParamsError" || !strings.HasPrefix(he.Detail.(string), tt.refused)) {
			t.Errorf("%s %v: %v, want %q", tt.model, tt.body, err, tt.refused)
		}
		body = maps.Clone(tt.body)
		dropped, err := responsesbridge.CheckMessagesParams(tt.model, body, true)
		if err != nil || !slices.Equal(dropped, tt.dropped) || len(body) != len(tt.body)-len(tt.dropped) {
			t.Errorf("%s %v dropped %v, left %v: %v", tt.model, tt.body, dropped, body, err)
		}
	}
}
