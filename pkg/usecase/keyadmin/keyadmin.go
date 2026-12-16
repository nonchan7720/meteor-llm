// Package keyadmin manages the virtual keys for the master key (LiteLLM's /key/generate, /key/update,
// /key/delete, /key/info, /key/list, /key/block and /key/unblock). Keys carry who uses them (alias,
// user, team, metadata) and when they expire; they have no model, budget or rate limits.
package keyadmin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// generatedKeyBytes is LiteLLM's LENGTH_OF_LITELLM_GENERATED_KEY: the random bytes of a key it makes.
const generatedKeyBytes = 16

// Service manages the keys of a repository.
type Service struct {
	keys apikey.Repository
	// Now is the clock; time.Now by default.
	Now func() time.Time
}

// New returns a Service over keys.
func New(keys apikey.Repository) *Service {
	return &Service{keys: keys, Now: time.Now}
}

// GenerateInput is a key to make.
type GenerateInput struct {
	// Secret is the key the caller chose; one is made when empty.
	Secret   string
	KeyAlias string
	UserID   string
	TeamID   string
	Metadata map[string]any
	// Duration is how long the key works ("30d", ...); empty for ever.
	Duration string
	Blocked  bool
	// By is the user id of the caller.
	By string
}

// Generated is a key made: the key itself, shown this once, and what is stored.
type Generated struct {
	Secret string
	Key    apikey.Key
}

// Generate makes and stores a key.
func (s *Service) Generate(ctx context.Context, in GenerateInput) (Generated, error) {
	secret := in.Secret
	if secret == "" {
		b := make([]byte, generatedKeyBytes)
		_, _ = rand.Read(b)
		secret = "sk-" + base64.RawURLEncoding.EncodeToString(b) // Python's secrets.token_urlsafe
	} else if !strings.HasPrefix(secret, "sk-") {
		return Generated{}, badRequest("Invalid key format. LiteLLM Virtual Key must start with 'sk-'. Received: " + masked(secret))
	}
	now := s.Now().UTC()
	expires, err := apikey.ExpiresAfter(now, in.Duration)
	if err != nil {
		return Generated{}, badRequest(err.Error())
	}
	k := apikey.Key{
		Token:     apikey.Hash(secret),
		KeyName:   apikey.Abbreviate(secret),
		KeyAlias:  in.KeyAlias,
		UserID:    in.UserID,
		TeamID:    in.TeamID,
		Metadata:  maps.Clone(in.Metadata),
		ExpiresAt: expires,
		Blocked:   in.Blocked,
		CreatedAt: now,
		UpdatedAt: now,
		CreatedBy: in.By,
		UpdatedBy: in.By,
	}
	if err := s.keys.Create(ctx, k); err != nil {
		if errors.Is(err, apikey.ErrAliasTaken) {
			return Generated{}, s.conflict(ctx, k)
		}
		return Generated{}, err
	}
	return Generated{Secret: secret, Key: k}, nil
}

// conflict is the error of a key that could not be stored for its alias or token.
func (s *Service) conflict(ctx context.Context, k apikey.Key) error {
	if _, err := s.keys.Get(ctx, k.Token); err == nil {
		return badRequest("This key already exists. Choose another key, or leave key out to have one made.")
	}
	return aliasTaken(k.KeyAlias)
}

func aliasTaken(alias string) error {
	return badRequest(fmt.Sprintf("Key with alias '%s' already exists. Unique key aliases across all keys are required.", alias))
}

// UpdateInput changes a key. Fields left nil keep their value.
type UpdateInput struct {
	// Key is the key or its hash; KeyAlias names the key when Key is empty.
	Key      string
	KeyAlias string
	// NewKeyAlias sets the alias; "" removes it.
	NewKeyAlias *string
	UserID      *string
	TeamID      *string
	Metadata    map[string]any
	// Duration restarts the key's life from now; ClearDuration makes it never expire.
	Duration      *string
	ClearDuration bool
	Blocked       *bool
	By            string
}

// Update changes a key and returns it as stored.
func (s *Service) Update(ctx context.Context, in UpdateInput) (apikey.Key, error) {
	var k apikey.Key
	var err error
	switch {
	case in.Key != "":
		k, err = s.find(ctx, in.Key)
	case in.KeyAlias != "":
		k, err = s.findAlias(ctx, in.KeyAlias)
	default:
		return apikey.Key{}, badRequest("one of key, key_alias must be provided")
	}
	if err != nil {
		return apikey.Key{}, err
	}
	if in.NewKeyAlias != nil {
		k.KeyAlias = *in.NewKeyAlias
	}
	if in.UserID != nil {
		k.UserID = *in.UserID
	}
	if in.TeamID != nil {
		k.TeamID = *in.TeamID
	}
	if in.Metadata != nil {
		k.Metadata = maps.Clone(in.Metadata)
	}
	now := s.Now().UTC()
	switch {
	case in.ClearDuration:
		k.ExpiresAt = nil
	case in.Duration != nil:
		if k.ExpiresAt, err = apikey.ExpiresAfter(now, *in.Duration); err != nil {
			return apikey.Key{}, badRequest(err.Error())
		}
	}
	if in.Blocked != nil {
		k.Blocked = *in.Blocked
	}
	k.UpdatedAt = now
	k.UpdatedBy = in.By
	if err := s.keys.Update(ctx, k); err != nil {
		if errors.Is(err, apikey.ErrAliasTaken) {
			return apikey.Key{}, aliasTaken(k.KeyAlias)
		}
		return apikey.Key{}, err
	}
	return k, nil
}

// SetBlocked blocks or unblocks a key (LiteLLM's /key/block and /key/unblock).
func (s *Service) SetBlocked(ctx context.Context, key string, blocked bool, by string) (apikey.Key, error) {
	return s.Update(ctx, UpdateInput{Key: key, Blocked: &blocked, By: by})
}

// Delete deletes the keys (keys or their hashes) and the keys with the aliases, all or none, and
// returns what was asked for.
func (s *Service) Delete(ctx context.Context, keys, aliases []string) ([]string, error) {
	if len(keys) == 0 && len(aliases) == 0 {
		return nil, badRequest("At least one of 'keys' or 'key_aliases' must be provided.")
	}
	var tokens []string
	for _, key := range keys {
		k, err := s.keys.Get(ctx, Token(key))
		if errors.Is(err, apikey.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		tokens = append(tokens, k.Token)
	}
	for _, alias := range aliases {
		found, _, err := s.keys.List(ctx, apikey.Filter{KeyAlias: alias})
		if err != nil {
			return nil, err
		}
		for _, k := range found {
			tokens = append(tokens, k.Token)
		}
	}
	asked := len(keys) + len(aliases)
	if len(tokens) != asked {
		return nil, notAllDeleted(asked, len(tokens))
	}
	deleted, err := s.keys.Delete(ctx, tokens)
	if err != nil {
		return nil, err
	}
	if len(deleted) != asked {
		return nil, notAllDeleted(asked, len(deleted))
	}
	return append(append([]string{}, keys...), aliases...), nil
}

func notAllDeleted(asked, found int) error {
	return badRequest(fmt.Sprintf("Not all keys passed in were deleted. This probably means you don't have access to delete all the keys passed in. Keys passed in=%d, Deleted keys =%d", asked, found))
}

// Info returns a key (the key or its hash).
func (s *Service) Info(ctx context.Context, key string) (apikey.Key, error) {
	return s.find(ctx, key)
}

// Page is a page of keys.
type Page struct {
	Keys        []apikey.Key
	TotalCount  int
	CurrentPage int
	TotalPages  int
}

// maxPageSize is the most keys LiteLLM's /key/list returns at once.
const maxPageSize = 100

// List returns a page of the keys the filter selects, newest first.
func (s *Service) List(ctx context.Context, f apikey.Filter, page, size int) (Page, error) {
	if page < 1 || size < 1 || size > maxPageSize {
		return Page{}, badRequest(fmt.Sprintf("page must be 1 or more and size between 1 and %d", maxPageSize))
	}
	f.Offset, f.Limit = (page-1)*size, size
	keys, total, err := s.keys.List(ctx, f)
	if err != nil {
		return Page{}, err
	}
	return Page{Keys: keys, TotalCount: total, CurrentPage: page, TotalPages: (total + size - 1) / size}, nil
}

// Token is the hash a key is stored by: a key (sk-...) is hashed, anything else is taken as its hash,
// as LiteLLM does.
func Token(key string) string {
	if strings.HasPrefix(key, "sk-") {
		return apikey.Hash(key)
	}
	return key
}

func (s *Service) find(ctx context.Context, key string) (apikey.Key, error) {
	k, err := s.keys.Get(ctx, Token(key))
	if errors.Is(err, apikey.ErrNotFound) {
		return apikey.Key{}, &hook.HTTPError{StatusCode: http.StatusNotFound, Detail: "Key not found."}
	}
	return k, err
}

func (s *Service) findAlias(ctx context.Context, alias string) (apikey.Key, error) {
	found, _, err := s.keys.List(ctx, apikey.Filter{KeyAlias: alias, Limit: 1})
	if err != nil {
		return apikey.Key{}, err
	}
	if len(found) == 0 {
		return apikey.Key{}, &hook.HTTPError{StatusCode: http.StatusNotFound, Detail: fmt.Sprintf("Key not found. No key with key_alias='%s'.", alias)}
	}
	return found[0], nil
}

func badRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: message}
}

// masked is a key as LiteLLM shows a malformed one: its first and last four characters.
func masked(key string) string {
	if len(key) > 8 {
		return key[:4] + "****" + key[len(key)-4:]
	}
	return "****"
}
