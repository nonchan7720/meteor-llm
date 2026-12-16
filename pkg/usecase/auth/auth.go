// Package auth authenticates callers by their key (LiteLLM's user_api_key_auth): the proxy's master
// keys, then the virtual keys in the key store.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// ProxyAdminName is the user id of a master key's caller (LiteLLM's litellm_proxy_admin_name).
const ProxyAdminName = "default_user_id"

// Authenticator checks a caller's key.
type Authenticator struct {
	hashes [][sha256.Size]byte
	keys   apikey.Repository
	now    func() time.Time
}

// New returns an Authenticator that accepts the given master keys and the keys stored in keys (nil
// for none). With no master key every caller is accepted, as in LiteLLM without a master key.
func New(masterKeys []string, keys apikey.Repository) *Authenticator {
	a := &Authenticator{keys: keys, now: time.Now}
	for _, k := range masterKeys {
		a.hashes = append(a.hashes, sha256.Sum256([]byte(k)))
	}
	return a
}

// Enabled reports whether callers need a key.
func (a *Authenticator) Enabled() bool {
	return len(a.hashes) > 0
}

// Authenticate returns who holds key, or a 401 *hook.HTTPError if the key is missing or not valid.
func (a *Authenticator) Authenticate(ctx context.Context, key string) (hook.UserAPIKeyAuth, error) {
	if !a.Enabled() {
		if key == "" {
			return hook.UserAPIKeyAuth{}, nil
		}
		return hook.UserAPIKeyAuth{APIKeyHash: apikey.Hash(key)}, nil
	}
	if key == "" {
		return hook.UserAPIKeyAuth{}, unauthorized("Authentication Error, No api key passed in.")
	}
	sum := sha256.Sum256([]byte(key))
	master := 0
	for _, h := range a.hashes {
		master |= subtle.ConstantTimeCompare(sum[:], h[:])
	}
	token := apikey.Hash(key)
	if master == 1 {
		return hook.UserAPIKeyAuth{APIKeyHash: token, UserID: ProxyAdminName, UserRole: hook.RoleProxyAdmin}, nil
	}
	if a.keys == nil {
		return hook.UserAPIKeyAuth{}, invalidToken()
	}
	k, err := a.keys.Get(ctx, token)
	switch {
	case errors.Is(err, apikey.ErrNotFound):
		return hook.UserAPIKeyAuth{}, invalidToken()
	case err != nil:
		return hook.UserAPIKeyAuth{}, fmt.Errorf("look up the api key: %w", err)
	case k.Blocked:
		return hook.UserAPIKeyAuth{}, unauthorized("Authentication Error, Key is blocked. Update via `/key/unblock` if you're an admin.")
	}
	if now := a.now(); k.Expired(now) {
		return hook.UserAPIKeyAuth{}, unauthorized(fmt.Sprintf("Authentication Error - Expired Key. Key Expiry time %s and current time %s",
			pyTime(*k.ExpiresAt), pyTime(now)))
	}
	return hook.UserAPIKeyAuth{APIKeyHash: token, KeyAlias: k.KeyAlias, UserID: k.UserID, TeamID: k.TeamID}, nil
}

func invalidToken() error {
	return unauthorized("Authentication Error, Invalid proxy server token passed.")
}

func unauthorized(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusUnauthorized, Detail: message}
}

// pyTime is t as Python's str() of an aware UTC datetime writes it.
func pyTime(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02 15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s + "+00:00"
}
