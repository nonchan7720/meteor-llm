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
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// ProxyAdminName is the user id of a master key's caller (LiteLLM's litellm_proxy_admin_name).
const ProxyAdminName = "default_user_id"

// Credential is the key a request carries.
type Credential struct {
	// Key is the key, "" when none could be read.
	Key string
	// Presented reports whether the request had a key header at all: one with a value that is not a
	// key is a malformed key, not a missing one.
	Presented bool
}

// Authenticator checks a caller's key.
type Authenticator struct {
	hashes [][sha256.Size]byte
	keys   apikey.Repository
	anyone bool
	// Now is the clock keys expire by.
	Now func() time.Time
}

// New returns an Authenticator that accepts the given master keys and the keys stored in keys (nil
// for none). With neither, it accepts nobody.
func New(masterKeys []string, keys apikey.Repository, opts ...Option) *Authenticator {
	a := &Authenticator{keys: keys, Now: time.Now}
	for _, k := range masterKeys {
		a.hashes = append(a.hashes, sha256.Sum256([]byte(k)))
	}
	for _, o := range opts {
		o(a)
	}
	return a
}

// Option changes how an Authenticator checks callers.
type Option func(*Authenticator)

// AllowAnyone accepts every caller while there is no master key, as LiteLLM does when it is
// permitted to start without one.
func AllowAnyone() Option {
	return func(a *Authenticator) { a.anyone = len(a.hashes) == 0 }
}

// Authenticate returns who holds the key, or a 401 *hook.ProxyError that is LiteLLM's if the key is
// missing or not valid.
func (a *Authenticator) Authenticate(ctx context.Context, c Credential) (hook.UserAPIKeyAuth, error) {
	key := c.Key
	if a.anyone {
		if key == "" {
			return hook.UserAPIKeyAuth{}, nil
		}
		return hook.UserAPIKeyAuth{APIKeyHash: apikey.Hash(key)}, nil
	}
	switch {
	case !c.Presented:
		return hook.UserAPIKeyAuth{}, authError("Authentication Error, No api key passed in.")
	case key == "":
		return hook.UserAPIKeyAuth{}, authError("Authentication Error, Malformed API Key passed in. Ensure Key has `Bearer ` prefix.")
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
		return hook.UserAPIKeyAuth{}, authError("Authentication Error, Invalid proxy server token passed. The key does not match " +
			"the master key, and no database is configured to look up virtual keys. Set DATABASE_URL to use virtual keys.")
	}
	if !strings.HasPrefix(key, "sk-") {
		return hook.UserAPIKeyAuth{}, notVirtualKey(key)
	}
	k, err := a.keys.Get(ctx, token)
	switch {
	case errors.Is(err, apikey.ErrNotFound):
		return hook.UserAPIKeyAuth{}, &hook.ProxyError{StatusCode: http.StatusUnauthorized,
			Message: "Authentication Error, Invalid API key provided.", Type: "token_not_found_in_db", Param: "key"}
	case err != nil:
		return hook.UserAPIKeyAuth{}, fmt.Errorf("look up the api key: %w", err)
	case k.IsBlocked():
		return hook.UserAPIKeyAuth{}, authError("Authentication Error, Key is blocked. Update via `/key/unblock` if you're an admin.")
	}
	if now := a.Now(); k.Expired(now) {
		return hook.UserAPIKeyAuth{}, &hook.ProxyError{StatusCode: http.StatusUnauthorized,
			Message: fmt.Sprintf("Authentication Error - Expired Key. Key Expiry time %s and current time %s",
				ExpiryTime(*k.ExpiresAt), ExpiryTime(now.Truncate(time.Microsecond))),
			Type: "expired_key", Param: "sk-..." + token[len(token)-4:]}
	}
	return hook.UserAPIKeyAuth{APIKeyHash: token, VirtualKey: true, KeyAlias: k.KeyAlias, UserID: k.UserID, TeamID: k.TeamID, KeyMetadata: k.Metadata,
		VectorStores: k.ObjectPermission.VectorStores, Files: k.ObjectPermission.Files}, nil
}

// notVirtualKey is LiteLLM's refusal of a key that is neither the master key nor a virtual key.
func notVirtualKey(key string) error {
	message := fmt.Sprintf("LiteLLM Virtual Key expected. Received=%s, expected to start with 'sk-'.", maskKey(key))
	if strings.Count(key, ".") == 2 {
		message += " This key has the structure of a JWT, but JWT auth is not enabled on this proxy, so it was treated " +
			"as a virtual key. Set `enable_jwt_auth: true` under `general_settings` in your proxy config to authenticate with JWTs."
	}
	return authError(message)
}

// maskKey is key as LiteLLM shows it in an error: its first and last four characters around
// "****", or only "****" for a key of eight characters or fewer.
func maskKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "****" + key[len(key)-4:]
}

func authError(message string) error {
	return &hook.ProxyError{StatusCode: http.StatusUnauthorized, Message: message, Type: "auth_error"}
}

// ExpiryTime is t in UTC as LiteLLM's auth core writes it: RFC 3339 with "Z", the fraction to 0, 3, 6
// or 9 digits, as few as hold it.
func ExpiryTime(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02T15:04:05")
	switch ns := t.Nanosecond(); {
	case ns == 0:
	case ns%1e6 == 0:
		s += fmt.Sprintf(".%03d", ns/1e6)
	case ns%1e3 == 0:
		s += fmt.Sprintf(".%06d", ns/1e3)
	default:
		s += fmt.Sprintf(".%09d", ns)
	}
	return s + "Z"
}
