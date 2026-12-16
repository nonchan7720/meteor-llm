package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

// memKeys is an apikey.Repository in memory.
type memKeys struct {
	keys map[string]apikey.Key
	err  error
}

func (m *memKeys) Create(_ context.Context, k apikey.Key) error { m.keys[k.Token] = k; return nil }
func (m *memKeys) Update(_ context.Context, k apikey.Key) error { m.keys[k.Token] = k; return nil }
func (m *memKeys) Get(_ context.Context, token string) (apikey.Key, error) {
	if m.err != nil {
		return apikey.Key{}, m.err
	}
	k, ok := m.keys[token]
	if !ok {
		return apikey.Key{}, apikey.ErrNotFound
	}
	return k, nil
}
func (m *memKeys) Delete(context.Context, []string) ([]string, error) { return nil, nil }
func (m *memKeys) List(context.Context, apikey.Filter) ([]apikey.Key, int, error) {
	return nil, 0, nil
}

func status(err error) int {
	if e, ok := errors.AsType[*hook.HTTPError](err); ok {
		return e.StatusCode
	}
	return 0
}

func TestAuthenticateMasterKey(t *testing.T) {
	a := auth.New([]string{"sk-1", "sk-2"}, nil)
	got, err := a.Authenticate(t.Context(), "sk-2")
	if err != nil || got.APIKeyHash != apikey.Hash("sk-2") || got.UserID != auth.ProxyAdminName || got.UserRole != hook.RoleProxyAdmin {
		t.Errorf("sk-2: %+v %v", got, err)
	}
	for _, key := range []string{"", "sk-3", "sk-1x"} {
		if _, err := a.Authenticate(t.Context(), key); status(err) != 401 {
			t.Errorf("%q: %v", key, err)
		}
	}
}

func TestNoMasterKeyAllowsAll(t *testing.T) {
	a := auth.New(nil, nil)
	if a.Enabled() {
		t.Error("enabled without keys")
	}
	if _, err := a.Authenticate(t.Context(), ""); err != nil {
		t.Error(err)
	}
}

func TestAuthenticateVirtualKey(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	keys := &memKeys{keys: map[string]apikey.Key{}}
	for _, k := range []apikey.Key{
		{Token: apikey.Hash("sk-ok"), KeyAlias: "ci", UserID: "alice", TeamID: "platform", ExpiresAt: &future},
		{Token: apikey.Hash("sk-old"), ExpiresAt: &past},
		{Token: apikey.Hash("sk-blocked"), Blocked: true},
	} {
		keys.keys[k.Token] = k
	}
	a := auth.New([]string{"sk-master"}, keys)

	got, err := a.Authenticate(t.Context(), "sk-ok")
	if err != nil || got.APIKeyHash != apikey.Hash("sk-ok") || got.KeyAlias != "ci" || got.UserID != "alice" || got.TeamID != "platform" || got.UserRole != "" {
		t.Errorf("sk-ok: %+v %v", got, err)
	}
	if _, err := a.Authenticate(t.Context(), "sk-master"); err != nil {
		t.Errorf("master: %v", err)
	}
	for key, want := range map[string]string{
		"sk-none":    "Authentication Error, Invalid proxy server token passed.",
		"sk-old":     "Authentication Error - Expired Key. Key Expiry time ",
		"sk-blocked": "Authentication Error, Key is blocked. Update via `/key/unblock` if you're an admin.",
	} {
		_, err := a.Authenticate(t.Context(), key)
		if status(err) != 401 || !strings.HasPrefix(err.Error(), "401: "+want) {
			t.Errorf("%s: %v", key, err)
		}
	}

	// a database that fails is not an invalid key
	keys.err = errors.New("connection refused")
	if _, err := a.Authenticate(t.Context(), "sk-ok"); err == nil || status(err) == 401 {
		t.Errorf("database down: %v", err)
	}
}
