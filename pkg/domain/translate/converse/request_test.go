package converse

import (
	"errors"
	"net/http"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// LiteLLM wraps the trailing user turns in guardContent when the optional params carry a
// guardrailConfig; that is not ported, so the request is refused rather than sent unguarded.
func TestRequestRefusesGuardrailConfig(t *testing.T) {
	t.Parallel()
	_, err := Request("amazon.nova-pro-v1:0",
		[]any{map[string]any{"role": "user", "content": "Hello"}},
		map[string]any{"guardrailConfig": map[string]any{"guardrailIdentifier": "g", "guardrailVersion": "1"}}, translate.RequestOptions{})
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v, want a 400 *hook.HTTPError", err)
	}
}
