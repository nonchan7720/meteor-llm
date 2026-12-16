// Package apikey is the proxy's virtual keys (LiteLLM's LiteLLM_VerificationToken): keys the master key
// issues, each naming who calls with it. A key is stored by its hash only; the key itself is shown once,
// when it is made.
//
// TODO(key-management): the master key's API to make, change and delete keys (LiteLLM's /key/generate,
// /key/update, /key/delete, /key/info, /key/list) is the next step; until then keys are stored directly.
package apikey

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// Key is a virtual key as it is stored.
type Key struct {
	// Token is the SHA-256 of the key, hex (LiteLLM's hash_token); it identifies the key.
	Token string
	// KeyName is the key abbreviated for display ("sk-...abcd").
	KeyName  string
	KeyAlias string
	UserID   string
	TeamID   string
	Metadata map[string]any
	// ExpiresAt is when the key stops working; nil for never.
	ExpiresAt *time.Time
	// Blocked keys do not authenticate.
	Blocked   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy string
	UpdatedBy string
}

// Expired reports whether the key has expired at now.
func (k Key) Expired(now time.Time) bool {
	return k.ExpiresAt != nil && k.ExpiresAt.Before(now)
}

// ErrNotFound is the error of a key that is not stored.
var ErrNotFound = errors.New("api key not found")

// ErrAliasTaken is the error of a key alias another key already has.
var ErrAliasTaken = errors.New("api key alias already exists")

// Filter selects the keys List returns.
type Filter struct {
	UserID   string
	TeamID   string
	KeyAlias string
	// Offset and Limit page the keys, newest first; a Limit of 0 is no limit.
	Offset int
	Limit  int
}

// Repository stores the keys.
type Repository interface {
	// Create stores a new key; ErrAliasTaken if its alias is in use.
	Create(ctx context.Context, k Key) error
	// Get returns the key with the token; ErrNotFound if there is none.
	Get(ctx context.Context, token string) (Key, error)
	// Update replaces the stored key of k.Token; ErrNotFound if there is none, ErrAliasTaken if its new
	// alias is in use.
	Update(ctx context.Context, k Key) error
	// Delete removes the keys with the tokens and returns those that were stored.
	Delete(ctx context.Context, tokens []string) ([]string, error)
	// List returns the keys the filter selects and how many there are in all.
	List(ctx context.Context, f Filter) ([]Key, int, error)
}

// Hash is the token a key is stored by (LiteLLM's hash_token: SHA-256, hex).
func Hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// minimumKeyLength is LiteLLM's MINIMUM_CUSTOM_KEY_LENGTH: a shorter key is abbreviated without its end.
const minimumKeyLength = 16

// Abbreviate is the key as it is shown once made (LiteLLM's abbreviate_api_key).
func Abbreviate(key string) string {
	if len(key) < minimumKeyLength {
		return "sk-..."
	}
	return "sk-..." + key[len(key)-4:]
}
