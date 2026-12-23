// Package budget is how the use cases that cost money find and check the scopes a call counts against.
package budget

import (
	"context"
	"errors"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// Scopes are the scopes a call counts against: its key's (see spend.Binding), and those its headers
// name, as named reads them, that the key lets them name. The error is for the client.
func Scopes(named spend.Headers, headers http.Header, keyMetadata map[string]any) ([]spend.Scope, error) {
	scopes, err := named.Scopes(headers)
	if err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "bad_request_error", Message: err.Error()}
	}
	binding, err := spend.BindingOf(keyMetadata)
	if err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusInternalServerError, Type: "internal_server_error",
			Message: "the key's cost scopes cannot be read: " + err.Error()}
	}
	if scopes, err = binding.Apply(scopes); err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusForbidden, Type: "auth_error", Message: err.Error()}
	}
	return scopes, nil
}

// Check refuses a call when one of its scopes spent its budget, as LiteLLM's BudgetExceededError does.
func Check(ctx context.Context, tracker *spend.Tracker, scopes []spend.Scope) error {
	err := tracker.Check(ctx, scopes)
	if exceeded, ok := errors.AsType[*spend.ExceededError](err); ok {
		return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "budget_exceeded",
			Class: "BudgetExceededError", Message: exceeded.Error()}
	}
	return err
}
