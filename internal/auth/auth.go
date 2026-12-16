// Package auth authenticates requests with the proxy's master keys (LiteLLM's user_api_key_auth for
// master keys).
//
// TODO(virtual-keys): virtual keys stored in a database (ent: SQLite, MySQL, PostgreSQL) with their
// own models, budgets and team/user identity are not supported yet.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/internal/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/hook"
)

// keyHeaders are the headers a key may come in, in the order they are read.
var keyHeaders = []string{"x-litellm-api-key", "Authorization", "x-api-key", "api-key"}

// Authenticator checks the key of a request.
type Authenticator struct {
	hashes [][sha256.Size]byte
}

// New returns an Authenticator that accepts the given master keys. With no keys every request is
// accepted, as in LiteLLM without a master key.
func New(masterKeys []string) *Authenticator {
	a := &Authenticator{}
	for _, k := range masterKeys {
		a.hashes = append(a.hashes, sha256.Sum256([]byte(k)))
	}
	return a
}

// Enabled reports whether requests need a key.
func (a *Authenticator) Enabled() bool {
	return len(a.hashes) > 0
}

// Authenticate returns who sent r, or an error for the client (401) if r carries no valid key.
func (a *Authenticator) Authenticate(r *http.Request) (hook.UserAPIKeyAuth, error) {
	key := Key(r)
	if !a.Enabled() {
		return hook.UserAPIKeyAuth{APIKeyHash: hash(key)}, nil
	}
	if key == "" {
		return hook.UserAPIKeyAuth{}, apierror.Unauthorized("Authentication Error, No api key passed in.")
	}
	sum := sha256.Sum256([]byte(key))
	ok := 0
	for _, h := range a.hashes {
		ok |= subtle.ConstantTimeCompare(sum[:], h[:])
	}
	if ok == 0 {
		return hook.UserAPIKeyAuth{}, apierror.Unauthorized("Authentication Error, Invalid proxy server token passed.")
	}
	return hook.UserAPIKeyAuth{APIKeyHash: hex.EncodeToString(sum[:])}, nil
}

// Key is the key r carries, without a "Bearer " prefix.
func Key(r *http.Request) string {
	for _, h := range keyHeaders {
		v := strings.TrimSpace(r.Header.Get(h))
		if v == "" {
			continue
		}
		if len(v) >= 7 && strings.EqualFold(v[:7], "bearer ") {
			v = strings.TrimSpace(v[7:])
		}
		return v
	}
	return ""
}

func hash(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
