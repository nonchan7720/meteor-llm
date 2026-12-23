// Package apikey is the proxy's virtual keys (LiteLLM's LiteLLM_VerificationToken): keys the master key
// issues, each naming who calls with it. A key is stored by its hash only; the key itself is shown once,
// when it is made.
package apikey

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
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
	// ObjectPermission is what the key may name of the providers' objects.
	ObjectPermission ObjectPermission
	// ExpiresAt is when the key stops working; nil for never.
	ExpiresAt *time.Time
	// Blocked keys do not authenticate; nil for a key never blocked or unblocked (LiteLLM's null).
	Blocked   *bool
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy string
	UpdatedBy string
}

// ObjectPermission is the objects of the providers a key may name by their ids (LiteLLM's object_permission); a nil
// list was never set.
type ObjectPermission struct {
	VectorStores []string
	Files        []string
}

// Set reports whether any of the lists was.
func (p ObjectPermission) Set() bool { return p.VectorStores != nil || p.Files != nil }

// Expired reports whether the key has expired at now.
func (k Key) Expired(now time.Time) bool {
	return k.ExpiresAt != nil && k.ExpiresAt.Before(now)
}

// IsBlocked reports whether the key is blocked.
func (k Key) IsBlocked() bool {
	return k.Blocked != nil && *k.Blocked
}

// The statuses of a key (LiteLLM's KeyStatus, without its archive of deleted keys).
const (
	StatusActive  = "active"
	StatusExpired = "expired"
	StatusRevoked = "revoked"
)

// Status is the key's status at now: revoked when blocked, else expired or active.
func (k Key) Status(now time.Time) string {
	switch {
	case k.IsBlocked():
		return StatusRevoked
	case k.Expired(now):
		return StatusExpired
	}
	return StatusActive
}

// MaxFieldLength is how many characters a key's alias, user id and team id hold.
const MaxFieldLength = 255

// ErrNotFound is the error of a key that is not stored.
var ErrNotFound = errors.New("api key not found")

// ErrAliasTaken is the error of a key alias another key already has.
var ErrAliasTaken = errors.New("api key alias already exists")

// Filter selects the keys List returns (LiteLLM's /key/list filters); empty fields select every key.
type Filter struct {
	// UserID and KeyAlias match exactly, or as case-insensitive substrings with Substring.
	UserID    string
	KeyAlias  string
	Substring bool
	TeamID    string
	// KeyAliases match exactly: a key with any of them is selected (when not nil).
	KeyAliases []string
	// Token is the key's hash.
	Token string
	// Search selects the key with this hash and the keys whose alias contains it (case-insensitive).
	Search string
	// Status (StatusActive, StatusExpired or StatusRevoked) and Expires (StatusActive: never or not
	// yet expired; StatusExpired) are the key's state at Now.
	Status  string
	Expires string
	Now     time.Time
	// Order sorts the keys; newest first when empty.
	Order []Order
	// Offset and Limit page the keys; a Limit of 0 is no limit.
	Offset int
	Limit  int
}

// Order is a field to sort keys by.
type Order struct {
	// Field is one of the Order* fields.
	Field string
	Desc  bool
}

// The fields keys sort by.
const (
	OrderCreatedAt = "created_at"
	OrderUpdatedAt = "updated_at"
	OrderToken     = "token"
	OrderKeyAlias  = "key_alias"
	// OrderExpires sorts keys that never expire last.
	OrderExpires = "expires"
)

// DefaultOrder is the order of keys when the filter has none: newest first (LiteLLM's).
var DefaultOrder = []Order{{Field: OrderCreatedAt, Desc: true}, {Field: OrderToken, Desc: true}}

// Matches reports whether the filter selects k (pages aside): what a Repository's List does.
func (f Filter) Matches(k Key) bool {
	is := func(want, got string) bool {
		if want == "" {
			return true
		}
		if f.Substring {
			return strings.Contains(strings.ToLower(got), strings.ToLower(want))
		}
		return got == want
	}
	switch {
	case !is(f.UserID, k.UserID), !is(f.KeyAlias, k.KeyAlias),
		f.TeamID != "" && k.TeamID != f.TeamID,
		f.KeyAliases != nil && (k.KeyAlias == "" || !slices.Contains(f.KeyAliases, k.KeyAlias)),
		f.Token != "" && k.Token != f.Token,
		f.Search != "" && k.Token != f.Search && !strings.Contains(strings.ToLower(k.KeyAlias), strings.ToLower(f.Search)),
		f.Status != "" && k.Status(f.Now) != f.Status,
		f.Expires == StatusExpired && !k.Expired(f.Now),
		f.Expires == StatusActive && k.Expired(f.Now):
		return false
	}
	return true
}

// Compare orders a before b (negative), after it (positive) or the same (0) by the orders.
func Compare(a, b Key, orders []Order) int {
	for _, o := range orders {
		var c int
		switch o.Field {
		case OrderCreatedAt:
			c = a.CreatedAt.Compare(b.CreatedAt)
		case OrderUpdatedAt:
			c = a.UpdatedAt.Compare(b.UpdatedAt)
		case OrderToken:
			c = strings.Compare(a.Token, b.Token)
		case OrderKeyAlias:
			c = strings.Compare(a.KeyAlias, b.KeyAlias)
		case OrderExpires:
			// never expiring keys last, whichever the direction
			switch {
			case a.ExpiresAt == nil && b.ExpiresAt == nil:
			case a.ExpiresAt == nil:
				return 1
			case b.ExpiresAt == nil:
				return -1
			default:
				c = a.ExpiresAt.Compare(*b.ExpiresAt)
			}
		}
		if o.Desc {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// Repository stores the keys.
type Repository interface {
	// Create stores a new key; ErrAliasTaken if its alias is in use.
	Create(ctx context.Context, k Key) error
	// Get returns the key with the token; ErrNotFound if there is none.
	Get(ctx context.Context, token string) (Key, error)
	// Update makes the change to the key with the token and returns it as stored, writing only the
	// fields the change sets, as LiteLLM does; ErrNotFound if there is no such key, ErrAliasTaken if its
	// new alias is in use.
	Update(ctx context.Context, token string, c Change) (Key, error)
	// Delete removes the keys with the tokens and returns those that were stored.
	Delete(ctx context.Context, tokens []string) ([]string, error)
	// List returns the keys the filter selects and how many there are in all.
	List(ctx context.Context, f Filter) ([]Key, int, error)
}

// Change is what an update of a key sets; nil fields keep their value.
type Change struct {
	// KeyAlias sets the alias; "" removes it.
	KeyAlias *string
	UserID   *string
	TeamID   *string
	// Metadata replaces the metadata when not nil.
	Metadata map[string]any
	// ObjectPermission replaces those of its lists that are not nil.
	ObjectPermission ObjectPermission
	// ExpiresAt sets when the key expires; ClearExpiresAt makes it never expire.
	ExpiresAt      *time.Time
	ClearExpiresAt bool
	Blocked        *bool
	UpdatedAt      time.Time
	UpdatedBy      string
}

// Apply is k with the change made.
func (c Change) Apply(k Key) Key {
	if c.KeyAlias != nil {
		k.KeyAlias = *c.KeyAlias
	}
	if c.UserID != nil {
		k.UserID = *c.UserID
	}
	if c.TeamID != nil {
		k.TeamID = *c.TeamID
	}
	if c.Metadata != nil {
		k.Metadata = maps.Clone(c.Metadata)
	}
	if c.ObjectPermission.VectorStores != nil {
		k.ObjectPermission.VectorStores = slices.Clone(c.ObjectPermission.VectorStores)
	}
	if c.ObjectPermission.Files != nil {
		k.ObjectPermission.Files = slices.Clone(c.ObjectPermission.Files)
	}
	switch {
	case c.ClearExpiresAt:
		k.ExpiresAt = nil
	case c.ExpiresAt != nil:
		k.ExpiresAt = new(*c.ExpiresAt)
	}
	if c.Blocked != nil {
		k.Blocked = new(*c.Blocked)
	}
	k.UpdatedAt, k.UpdatedBy = c.UpdatedAt, c.UpdatedBy
	return k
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
