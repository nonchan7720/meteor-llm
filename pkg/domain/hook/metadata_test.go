package hook_test

import (
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The keys the proxy owns go from every bucket of a client's metadata; the client's own stay.
func TestStripProxyOwnedMetadata(t *testing.T) {
	t.Parallel()
	metadata := map[string]any{"user_api_key_alias": "a", "applied_guardrails": "b", "routing_decision": "c",
		"_autorouter_baseline_route": "d", "plain": "z"}
	litellm := map[string]any{"max_agentic_loops": 3, "user_id": "u"}
	hook.StripProxyOwnedMetadata(metadata, nil, litellm)
	if want := map[string]any{"_autorouter_baseline_route": "d", "plain": "z"}; !reflect.DeepEqual(metadata, want) {
		t.Errorf("metadata %v, want %v", metadata, want)
	}
	if want := map[string]any{"user_id": "u"}; !reflect.DeepEqual(litellm, want) {
		t.Errorf("litellm_metadata %v, want %v", litellm, want)
	}
}
