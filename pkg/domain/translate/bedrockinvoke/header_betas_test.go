package bedrockinvoke

import (
	"net/http"
	"testing"
)

// The anthropic-beta header InvokeModel is sent with carries the client's betas Bedrock serves,
// under Bedrock's names, sorted; the betas the model accepts as sent come after them.
func TestHeaderBetas(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, model, client, want string
	}{
		{"none", "anthropic.claude-3-haiku-20240307-v1:0", "", ""},
		{"served and not", "anthropic.claude-3-haiku-20240307-v1:0", "files-api-2025-04-14, context-1m-2025-08-07", "context-1m-2025-08-07"},
		{"renamed", "anthropic.claude-3-haiku-20240307-v1:0", "advanced-tool-use-2025-11-20", "tool-search-tool-2025-10-19"},
		{"none served", "anthropic.claude-3-haiku-20240307-v1:0", "files-api-2025-04-14", ""},
		{"sorted, once", "anthropic.claude-3-haiku-20240307-v1:0", "effort-2025-11-24,context-1m-2025-08-07,effort-2025-11-24",
			"context-1m-2025-08-07,effort-2025-11-24"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			if tt.client != "" {
				h.Set("Anthropic-Beta", tt.client)
			}
			if got := HeaderBetas(tt.model, h); got != tt.want {
				t.Errorf("HeaderBetas = %q, want %q", got, tt.want)
			}
		})
	}
}
