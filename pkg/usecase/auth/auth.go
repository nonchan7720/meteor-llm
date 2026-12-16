// Package auth authenticates callers by their key: the proxy's master keys (LiteLLM's
// user_api_key_auth for master keys).
//
// TODO(virtual-keys): virtual keys stored in a database (ent: SQLite, MySQL, PostgreSQL) with their
// own models, budgets and team/user identity are not supported yet. They go behind a repository
// interface in the domain layer, implemented in the infrastructure layer.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Authenticator checks a caller's key.
type Authenticator struct {
	hashes [][sha256.Size]byte
}

// New returns an Authenticator that accepts the given master keys. With no keys every caller is
// accepted, as in LiteLLM without a master key.
func New(masterKeys []string) *Authenticator {
	a := &Authenticator{}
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
func (a *Authenticator) Authenticate(key string) (hook.UserAPIKeyAuth, error) {
	if !a.Enabled() {
		return hook.UserAPIKeyAuth{APIKeyHash: hash(key)}, nil
	}
	if key == "" {
		return hook.UserAPIKeyAuth{}, unauthorized("Authentication Error, No api key passed in.")
	}
	sum := sha256.Sum256([]byte(key))
	ok := 0
	for _, h := range a.hashes {
		ok |= subtle.ConstantTimeCompare(sum[:], h[:])
	}
	if ok == 0 {
		return hook.UserAPIKeyAuth{}, unauthorized("Authentication Error, Invalid proxy server token passed.")
	}
	return hook.UserAPIKeyAuth{APIKeyHash: hex.EncodeToString(sum[:])}, nil
}

func unauthorized(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusUnauthorized, Detail: message}
}

// hash is the key's hash as LiteLLM stores it (hash_token: SHA-256, hex).
func hash(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
