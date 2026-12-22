// Package keyadmin manages the virtual keys for the master key (LiteLLM's /key/generate, /key/update,
// /key/delete, /key/info, /key/list, /key/block and /key/unblock). Keys carry who uses them (alias,
// user, team, metadata) and when they expire; they have no model, budget or rate limits.
package keyadmin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// generatedKeyBytes is LiteLLM's LENGTH_OF_LITELLM_GENERATED_KEY: the random bytes of a key it makes.
const generatedKeyBytes = 16

// minimumKeyLength is LiteLLM's MINIMUM_CUSTOM_KEY_LENGTH: the shortest key a caller may choose.
const minimumKeyLength = 16

// The error types LiteLLM's key routes answer with.
const (
	typeBadRequest     = "bad_request_error"
	typeInvalidRequest = "invalid_request_error"
	typeNotFound       = "not_found_error"
	typeInternal       = "internal_server_error"
)

// Service manages the keys of a repository.
type Service struct {
	keys apikey.Repository
	// MasterKeys are the proxy's master keys, which no virtual key may have as its value.
	MasterKeys []string
	// Now is the clock; time.Now by default.
	Now func() time.Time
}

// New returns a Service over keys.
func New(keys apikey.Repository) *Service {
	return &Service{keys: keys, Now: time.Now}
}

// now is the time a change is stored at: to the millisecond, as LiteLLM's database keeps it.
func (s *Service) now() time.Time {
	return s.Now().UTC().Truncate(time.Millisecond)
}

// GenerateInput is a key to make.
type GenerateInput struct {
	// Secret is the key the caller chose; one is made when empty.
	Secret   string
	KeyAlias string
	UserID   string
	TeamID   string
	Metadata map[string]any
	// Duration is how long the key works ("30d", ...); nil for ever.
	Duration *string
	Blocked  *bool
	// By is the user id of the caller.
	By string
}

// Generated is a key made: the key itself, shown this once, and what is stored.
type Generated struct {
	Secret string
	Key    apikey.Key
}

// Generate makes and stores a key. A key that is stored already is answered as if it were made, and
// stays as it is stored (see made). Only the master key makes keys (the route refuses the others).
func (s *Service) Generate(ctx context.Context, in GenerateInput) (Generated, error) {
	if err := validAlias(in.KeyAlias); err != nil {
		return Generated{}, err
	}
	if err := fitting(map[string]*string{"key_alias": &in.KeyAlias, "user_id": &in.UserID, "team_id": &in.TeamID}); err != nil {
		return Generated{}, err
	}
	secret := in.Secret
	switch {
	case secret == "":
		b := make([]byte, generatedKeyBytes)
		_, _ = rand.Read(b)
		secret = "sk-" + base64.RawURLEncoding.EncodeToString(b) // Python's secrets.token_urlsafe
	case !strings.HasPrefix(secret, "sk-"):
		return Generated{}, detailError(http.StatusBadRequest, "Invalid key format. LiteLLM Virtual Key must start with 'sk-'. Received: "+masked(secret))
	case len(secret) < minimumKeyLength:
		return Generated{}, detailError(http.StatusBadRequest, fmt.Sprintf("Invalid key format. LiteLLM Virtual Key must be at least %d characters long.", minimumKeyLength))
	}
	if err := s.aliasFree(ctx, in.KeyAlias, ""); err != nil {
		return Generated{}, err
	}
	if err := costBinding(in.Metadata); err != nil {
		return Generated{}, err
	}
	for _, master := range s.MasterKeys {
		if subtle.ConstantTimeCompare([]byte(secret), []byte(master)) == 1 {
			return Generated{}, keyTaken
		}
	}
	now := s.now()
	k := apikey.Key{
		Token:     apikey.Hash(secret),
		KeyName:   apikey.Abbreviate(secret),
		KeyAlias:  in.KeyAlias,
		UserID:    in.UserID,
		TeamID:    in.TeamID,
		Metadata:  maps.Clone(in.Metadata),
		Blocked:   in.Blocked,
		CreatedAt: now,
		UpdatedAt: now,
		CreatedBy: in.By,
		UpdatedBy: in.By,
	}
	if in.Duration != nil {
		expires, err := apikey.ExpiresAfter(now, *in.Duration)
		if err != nil {
			// LiteLLM's /key/generate lets the ValueError through as a 500
			return Generated{}, &hook.ProxyError{StatusCode: http.StatusInternalServerError, Message: err.Error(), Type: typeInternal}
		}
		k.ExpiresAt = &expires
	}
	err := s.keys.Create(ctx, k)
	if errors.Is(err, apikey.ErrAliasTaken) {
		k, err = s.made(ctx, k)
	}
	if err != nil {
		return Generated{}, err
	}
	return Generated{Secret: secret, Key: k}, nil
}

// keyTaken is the error of a key whose value is a master key's.
var keyTaken = &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: "key",
	Message: "This key already exists. Choose another key, or leave key out to have one made."}

// made is what a key that could not be stored is answered with: an error when its alias is another
// key's, and what was asked for when the key itself is stored, with the times of the stored key.
// LiteLLM's insert_data upserts the key with nothing to update: the stored key keeps its alias, user,
// team, metadata, expiry and block, and the answer does not tell.
func (s *Service) made(ctx context.Context, k apikey.Key) (apikey.Key, error) {
	if err := s.aliasFree(ctx, k.KeyAlias, k.Token); err != nil {
		return apikey.Key{}, err
	}
	stored, err := s.keys.Get(ctx, k.Token)
	if err != nil {
		return apikey.Key{}, err
	}
	k.CreatedAt, k.UpdatedAt = stored.CreatedAt, stored.UpdatedAt
	return k, nil
}

// aliasFree is the error of an alias another key than token has (LiteLLM's _enforce_unique_key_alias).
func (s *Service) aliasFree(ctx context.Context, alias, token string) error {
	if alias == "" {
		return nil
	}
	found, _, err := s.keys.List(ctx, apikey.Filter{KeyAliases: []string{alias}})
	if err != nil {
		return err
	}
	for _, k := range found {
		if k.Token != token {
			return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: "key_alias",
				Message: fmt.Sprintf("Key with alias '%s' already exists. Unique key aliases across all keys are required.", alias)}
		}
	}
	return nil
}

// unsafeAlias is LiteLLM's _UNSAFE_SECRET_NAME_PATTERN: a ".." path segment or a control character.
var unsafeAlias = regexp.MustCompile(`(^|/)\.\.(/|$)|[\x00-\x1f\x7f-\x9f\x{2028}\x{2029}]`)

// fitting is the error of the first field (by name) too long for the store, nil when all fit; a
// nil field is not set.
func fitting(fields map[string]*string) error {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if v := fields[name]; v != nil && utf8.RuneCountInString(*v) > apikey.MaxFieldLength {
			return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: name,
				Message: fmt.Sprintf("Invalid %s: at most %d characters", name, apikey.MaxFieldLength)}
		}
	}
	return nil
}

// validAlias is the error of an alias LiteLLM refuses (its _validate_key_alias_format).
func validAlias(alias string) error {
	if unsafeAlias.MatchString(alias) {
		return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: "key_alias",
			Message: `Invalid key_alias: must not contain control characters (such as tab or newline) or a ".." path segment`}
	}
	return nil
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
	// Duration restarts the key's life from now ("" leaves it as it is); ClearDuration makes it never
	// expire.
	Duration      *string
	ClearDuration bool
	Blocked       *bool
	By            string
}

// Update changes a key and returns it as stored.
func (s *Service) Update(ctx context.Context, in UpdateInput) (apikey.Key, error) {
	var k apikey.Key
	var err error
	if in.Key != "" {
		k, err = s.find(ctx, in.Key)
	} else {
		k, err = s.findAlias(ctx, in.KeyAlias)
	}
	if err != nil {
		return apikey.Key{}, err
	}
	if err := fitting(map[string]*string{"key_alias": in.NewKeyAlias, "user_id": in.UserID, "team_id": in.TeamID}); err != nil {
		return apikey.Key{}, err
	}
	if err := costBinding(in.Metadata); err != nil {
		return apikey.Key{}, err
	}
	now := s.now()
	c := apikey.Change{UserID: in.UserID, TeamID: in.TeamID, Metadata: in.Metadata, Blocked: in.Blocked, UpdatedAt: now, UpdatedBy: in.By}
	if in.NewKeyAlias != nil && *in.NewKeyAlias != k.KeyAlias {
		if err := validAlias(*in.NewKeyAlias); err != nil {
			return apikey.Key{}, err
		}
		if err := s.aliasFree(ctx, *in.NewKeyAlias, k.Token); err != nil {
			return apikey.Key{}, err
		}
		c.KeyAlias = in.NewKeyAlias
	}
	switch {
	case in.ClearDuration:
		c.ClearExpiresAt = true
	case in.Duration != nil && *in.Duration != "":
		expires, err := apikey.ExpiresAfter(now, *in.Duration)
		if err != nil {
			return apikey.Key{}, &hook.ProxyError{StatusCode: http.StatusBadRequest, Message: err.Error(), Type: typeInvalidRequest}
		}
		c.ExpiresAt = &expires
	}
	// only what the request sets is written: a change made meanwhile to another field stays
	updated, err := s.keys.Update(ctx, k.Token, c)
	switch {
	case errors.Is(err, apikey.ErrAliasTaken) && c.KeyAlias != nil:
		// taken since it was checked
		return apikey.Key{}, s.aliasFree(ctx, *c.KeyAlias, k.Token)
	case errors.Is(err, apikey.ErrNotFound):
		return apikey.Key{}, keyNotFound()
	case err != nil:
		return apikey.Key{}, err
	}
	return updated, nil
}

// SetBlocked blocks or unblocks a key (LiteLLM's /key/block and /key/unblock).
func (s *Service) SetBlocked(ctx context.Context, key string, blocked bool, by string) (apikey.Key, error) {
	if key == "" {
		return apikey.Key{}, &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: "key", Message: "Invalid key format."}
	}
	return s.Update(ctx, UpdateInput{Key: key, Blocked: &blocked, By: by})
}

// Delete deletes the keys (keys or their hashes) or, when no key is given, the keys with the aliases,
// and returns what was asked for (LiteLLM's /key/delete). It fails only when it finds no key.
func (s *Service) Delete(ctx context.Context, keys, aliases []string) ([]string, error) {
	var tokens []string
	asked := keys
	switch {
	case len(keys) > 0:
		for _, key := range keys {
			tokens = append(tokens, Token(key))
		}
	case len(aliases) > 0:
		asked = aliases
		found, _, err := s.keys.List(ctx, apikey.Filter{KeyAliases: aliases})
		if err != nil {
			return nil, err
		}
		for _, k := range found {
			tokens = append(tokens, k.Token)
		}
	default:
		return nil, &hook.ProxyError{StatusCode: http.StatusUnprocessableEntity, Message: "At least one of 'keys' or 'key_aliases' must be provided."}
	}
	deleted, err := s.keys.Delete(ctx, tokens)
	if err != nil {
		return nil, err
	}
	if len(deleted) == 0 {
		return nil, detailError(http.StatusNotFound, "No keys found")
	}
	return append([]string{}, asked...), nil
}

// Info returns a key (the key or its hash).
func (s *Service) Info(ctx context.Context, key string) (apikey.Key, error) {
	k, err := s.keys.Get(ctx, Token(key))
	if errors.Is(err, apikey.ErrNotFound) {
		return apikey.Key{}, &hook.ProxyError{StatusCode: http.StatusNotFound, Type: typeNotFound, Param: "key", Message: "Key not found in database"}
	}
	return k, err
}

// Page is a page of keys.
type Page struct {
	Keys        []apikey.Key
	TotalCount  int
	CurrentPage int
	TotalPages  int
}

// ListInput is what /key/list asks for.
type ListInput struct {
	Filter apikey.Filter
	// Page (from 1) and Size (1 to 100) page the keys.
	Page, Size int
	// Status is "active", "expired", "revoked" or "deleted"; Expires is "active" or "expired".
	Status, Expires string
	// SortBy is one of LiteLLM's sort columns; SortOrder is "asc" or "desc" (the default).
	SortBy, SortOrder string
	// Unmatched is a filter on what keys here do not have (an organization, a project, ...): it
	// selects no key.
	Unmatched bool
}

// sortColumns are the columns LiteLLM's /key/list sorts by, in its order; those keys here do not have
// (spend, budgets, limits, last use) are the same for every key.
var sortColumns = []string{"spend", "max_budget", "created_at", "updated_at", "token", "key_alias", "expires", "last_active", "budget_reset_at", "total_spend", "tpm_limit", "rpm_limit"}

var sortFields = map[string]string{"created_at": apikey.OrderCreatedAt, "updated_at": apikey.OrderUpdatedAt, "token": apikey.OrderToken,
	"key_alias": apikey.OrderKeyAlias, "expires": apikey.OrderExpires}

// List returns a page of the keys the input selects, newest first unless sorted.
func (s *Service) List(ctx context.Context, in ListInput) (Page, error) {
	f := in.Filter
	f.Now = s.Now().UTC()
	switch in.Status {
	case "", apikey.StatusActive, apikey.StatusExpired, apikey.StatusRevoked:
		f.Status = in.Status
	case "deleted":
		// LiteLLM reads its archive of deleted keys, which is not kept here
		in.Unmatched = true
	default:
		return Page{}, detailError(http.StatusBadRequest, "Invalid status value. Supported: 'active', 'expired', 'revoked', 'deleted'.")
	}
	switch in.Expires {
	case "", apikey.StatusActive, apikey.StatusExpired:
		f.Expires = in.Expires
	default:
		return Page{}, detailError(http.StatusBadRequest, "Invalid expires value. Supported: 'active', 'expired'.")
	}
	if in.SortBy != "" {
		if !slices.Contains(sortColumns, in.SortBy) {
			return Page{}, detailError(http.StatusBadRequest, "Invalid sort column. Must be one of: "+strings.Join(sortColumns, ", "))
		}
		order := strings.ToLower(in.SortOrder)
		if order == "" {
			order = "desc"
		}
		if order != "asc" && order != "desc" {
			return Page{}, detailError(http.StatusBadRequest, "Invalid sort order. Must be 'asc' or 'desc'")
		}
		if field, ok := sortFields[in.SortBy]; ok {
			f.Order = []apikey.Order{{Field: field, Desc: order == "desc"}}
		} else {
			f.Order = []apikey.Order{{Field: apikey.OrderToken}}
		}
	}
	if in.Unmatched {
		return Page{Keys: []apikey.Key{}, CurrentPage: in.Page}, nil
	}
	f.Offset, f.Limit = (in.Page-1)*in.Size, in.Size
	keys, total, err := s.keys.List(ctx, f)
	if err != nil {
		return Page{}, err
	}
	return Page{Keys: keys, TotalCount: total, CurrentPage: in.Page, TotalPages: (total + in.Size - 1) / in.Size}, nil
}

// Token is the hash a key is stored by: a key (sk-...) is hashed, anything else is taken as its hash,
// as LiteLLM does.
func Token(key string) string {
	if strings.HasPrefix(key, "sk-") {
		return apikey.Hash(key)
	}
	return key
}

func keyNotFound() error {
	return &hook.ProxyError{StatusCode: http.StatusNotFound, Type: typeNotFound, Param: "key", Message: "Key not found."}
}

func (s *Service) find(ctx context.Context, key string) (apikey.Key, error) {
	k, err := s.keys.Get(ctx, Token(key))
	if errors.Is(err, apikey.ErrNotFound) {
		return apikey.Key{}, keyNotFound()
	}
	return k, err
}

func (s *Service) findAlias(ctx context.Context, alias string) (apikey.Key, error) {
	found, _, err := s.keys.List(ctx, apikey.Filter{KeyAliases: []string{alias}, Limit: 1})
	if err != nil {
		return apikey.Key{}, err
	}
	if len(found) == 0 {
		return apikey.Key{}, &hook.ProxyError{StatusCode: http.StatusNotFound, Type: typeNotFound, Param: "key_alias",
			Message: fmt.Sprintf("Key not found. No key with key_alias='%s'.", alias)}
	}
	return found[0], nil
}

// detailError is LiteLLM's HTTPException(detail={"error": message}): the client reads the detail as
// Python writes the dict.
func detailError(status int, message string) error {
	return &hook.ProxyError{StatusCode: status, Type: typeInvalidRequest, Message: "{'error': " + pyRepr(message) + "}"}
}

// pyRepr is a string as Python's repr writes it.
func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}

// masked is a key as LiteLLM shows a malformed one: its first and last four characters.
func masked(key string) string {
	if len(key) > 8 {
		return key[:4] + "****" + key[len(key)-4:]
	}
	return "****"
}

// costBinding refuses metadata whose cost scopes (see spend.Binding) cannot be read.
func costBinding(metadata map[string]any) error {
	if _, err := spend.BindingOf(metadata); err != nil {
		return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: typeBadRequest, Param: "metadata", Message: err.Error()}
	}
	return nil
}
