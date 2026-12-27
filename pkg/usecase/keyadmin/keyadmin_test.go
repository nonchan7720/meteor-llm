package keyadmin_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

// now has microseconds: what is stored is cut to milliseconds, as LiteLLM's database keeps it
var now = time.Date(2026, 12, 16, 10, 0, 0, 123456000, time.UTC)

var stored = now.Truncate(time.Millisecond)

func newService(keys ...apikey.Key) (*keyadmin.Service, *apikeytest.Memory) {
	repo := apikeytest.New(keys...)
	s := keyadmin.New(repo)
	s.Now = func() time.Time { return now }
	return s, repo
}

// proxyError is the error's status, message, type and param, as the client receives them.
type proxyError struct {
	status         int
	message, typ   string
	param          string
	isProxyError   bool
	underlyingText string
}

func asProxyError(err error) proxyError {
	if e, ok := errors.AsType[*hook.ProxyError](err); ok {
		return proxyError{status: e.StatusCode, message: e.Message, typ: e.Type, param: e.Param, isProxyError: true}
	}
	if err != nil {
		return proxyError{underlyingText: err.Error()}
	}
	return proxyError{}
}

func TestGenerate(t *testing.T) {
	t.Parallel()
	s, repo := newService()
	got, err := s.Generate(t.Context(), keyadmin.GenerateInput{KeyAlias: "ci", UserID: "alice", TeamID: "t", Duration: new("30d"),
		Metadata: map[string]any{"env": "prod"}, By: "default_user_id"})
	if err != nil {
		t.Fatal(err)
	}
	// LiteLLM's key: sk- and token_urlsafe(16)
	if !strings.HasPrefix(got.Secret, "sk-") || len(got.Secret) != 3+22 {
		t.Errorf("key %q", got.Secret)
	}
	k, err := repo.Get(t.Context(), apikey.Hash(got.Secret))
	if err != nil {
		t.Fatal(err)
	}
	want := stored.AddDate(0, 0, 30)
	if k.KeyAlias != "ci" || k.UserID != "alice" || k.TeamID != "t" || k.Metadata["env"] != "prod" ||
		k.ExpiresAt == nil || !k.ExpiresAt.Equal(want) || k.KeyName != apikey.Abbreviate(got.Secret) || k.Blocked != nil ||
		k.CreatedBy != "default_user_id" || k.UpdatedBy != "default_user_id" || !k.CreatedAt.Equal(stored) || !k.UpdatedAt.Equal(stored) {
		t.Errorf("stored %+v", k)
	}
	if got.Key.Token != k.Token {
		t.Errorf("returned %+v", got.Key)
	}

	// a key the caller chose; blocked is kept as given
	custom, err := s.Generate(t.Context(), keyadmin.GenerateInput{Secret: "sk-my-own-key-123", Blocked: new(false)})
	if err != nil || custom.Secret != "sk-my-own-key-123" || custom.Key.ExpiresAt != nil || custom.Key.Blocked == nil || *custom.Key.Blocked {
		t.Errorf("custom %+v %v", custom, err)
	}
	// a duration past what time.Duration holds
	if long, err := s.Generate(t.Context(), keyadmin.GenerateInput{Duration: new("110000d")}); err != nil || long.Key.ExpiresAt.Year() != 2328 {
		t.Errorf("110000d: %+v %v", long, err)
	}
}

// TestGenerateStoredKey: a key that is stored already is answered as it was asked for, with the times
// of the stored one, which does not change (LiteLLM's upsert updates nothing).
func TestGenerateStoredKey(t *testing.T) {
	t.Parallel()
	const secret = "sk-my-own-key-123"
	then := stored.Add(-time.Hour)
	before := apikey.Key{Token: apikey.Hash(secret), KeyName: "sk-...-123", KeyAlias: "ci", UserID: "alice", TeamID: "t",
		Metadata: map[string]any{"env": "prod"}, CreatedAt: then, UpdatedAt: then, CreatedBy: "default_user_id"}
	s, repo := newService(before)
	got, err := s.Generate(t.Context(), keyadmin.GenerateInput{Secret: secret, KeyAlias: "ci2", UserID: "bob", Duration: new("1d"), Blocked: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if k := got.Key; got.Secret != secret || k.Token != before.Token || k.KeyAlias != "ci2" || k.UserID != "bob" || k.TeamID != "" ||
		k.ExpiresAt == nil || k.Blocked == nil || !*k.Blocked || !k.CreatedAt.Equal(then) || !k.UpdatedAt.Equal(then) {
		t.Errorf("answered %+v", got)
	}
	if after, err := repo.Get(t.Context(), before.Token); err != nil || !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v %v, want it unchanged", after, err)
	}
}

func TestGenerateErrors(t *testing.T) {
	t.Parallel()
	s, _ := newService(apikey.Key{Token: apikey.Hash("sk-my-own-key-123"), KeyAlias: "ci"})
	for _, tt := range []struct {
		in   keyadmin.GenerateInput
		want proxyError
	}{
		// LiteLLM's HTTPException(detail={"error": ...}) shows the detail as Python writes the dict
		{keyadmin.GenerateInput{Secret: "my-key"}, proxyError{status: 400, typ: "invalid_request_error",
			message: `{'error': "Invalid key format. LiteLLM Virtual Key must start with 'sk-'. Received: ****"}`}},
		{keyadmin.GenerateInput{Secret: "plain-key-0001"}, proxyError{status: 400, typ: "invalid_request_error",
			message: `{'error': "Invalid key format. LiteLLM Virtual Key must start with 'sk-'. Received: plai****0001"}`}},
		{keyadmin.GenerateInput{Secret: "sk-short"}, proxyError{status: 400, typ: "invalid_request_error",
			message: `{'error': 'Invalid key format. LiteLLM Virtual Key must be at least 16 characters long.'}`}},
		{keyadmin.GenerateInput{KeyAlias: "ci"}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: "Key with alias 'ci' already exists. Unique key aliases across all keys are required."}},
		// the alias is checked before the key
		{keyadmin.GenerateInput{Secret: "sk-my-own-key-123", KeyAlias: "ci"}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: "Key with alias 'ci' already exists. Unique key aliases across all keys are required."}},
		{keyadmin.GenerateInput{KeyAlias: "a\tb"}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: `Invalid key_alias: must not contain control characters (such as tab or newline) or a ".." path segment`}},
		{keyadmin.GenerateInput{KeyAlias: "x/../y"}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: `Invalid key_alias: must not contain control characters (such as tab or newline) or a ".." path segment`}},
		{keyadmin.GenerateInput{KeyAlias: "line\u2028sep"}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: `Invalid key_alias: must not contain control characters (such as tab or newline) or a ".." path segment`}},
		// LiteLLM answers a duration it cannot read with a 500
		{keyadmin.GenerateInput{Duration: new("soon")}, proxyError{status: 500, typ: "internal_server_error", message: "Invalid duration format"}},
		{keyadmin.GenerateInput{Duration: new("")}, proxyError{status: 500, typ: "internal_server_error", message: "Invalid duration format"}},
		{keyadmin.GenerateInput{Duration: new("-1")}, proxyError{status: 500, typ: "internal_server_error", message: "Invalid duration format"}},
		{keyadmin.GenerateInput{Duration: new("45")}, proxyError{status: 500, typ: "internal_server_error", message: "Unsupported duration unit, passed duration: 45"}},
		// the store holds 255 characters of these: a longer value is the caller's mistake, not a 500
		{keyadmin.GenerateInput{KeyAlias: strings.Repeat("a", 256)}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: "Invalid key_alias: at most 255 characters"}},
		{keyadmin.GenerateInput{UserID: strings.Repeat("u", 256)}, proxyError{status: 400, typ: "bad_request_error", param: "user_id",
			message: "Invalid user_id: at most 255 characters"}},
		{keyadmin.GenerateInput{TeamID: strings.Repeat("t", 256)}, proxyError{status: 400, typ: "bad_request_error", param: "team_id",
			message: "Invalid team_id: at most 255 characters"}},
	} {
		_, err := s.Generate(t.Context(), tt.in)
		tt.want.isProxyError = true
		if got := asProxyError(err); got != tt.want {
			t.Errorf("%+v:\n got  %+v\n want %+v", tt.in, got, tt.want)
		}
	}
	if _, err := s.Generate(t.Context(), keyadmin.GenerateInput{KeyAlias: strings.Repeat("é", 255)}); err != nil {
		t.Errorf("255 characters: %v", err)
	}
	long := strings.Repeat("x", 256)
	for _, in := range []keyadmin.UpdateInput{{Key: "sk-my-own-key-123", NewKeyAlias: &long}, {Key: "sk-my-own-key-123", UserID: &long}, {Key: "sk-my-own-key-123", TeamID: &long}} {
		if _, err := s.Update(t.Context(), in); asProxyError(err).status != 400 {
			t.Errorf("update %+v: %v", in, err)
		}
	}
	// "..." inside a name is not a path segment
	if _, err := s.Generate(t.Context(), keyadmin.GenerateInput{KeyAlias: "release-1.0..2"}); err != nil {
		t.Errorf("release-1.0..2: %v", err)
	}
}

// TestGenerateRefusesAMasterKey: a virtual key with a master key's value would be a second name for
// the master key, which authenticates first.
func TestGenerateRefusesAMasterKey(t *testing.T) {
	t.Parallel()
	s, repo := newService()
	s.MasterKeys = []string{"sk-the-master-key-1"}
	_, err := s.Generate(t.Context(), keyadmin.GenerateInput{Secret: "sk-the-master-key-1"})
	if got := asProxyError(err); got.status != 400 || got.param != "key" {
		t.Errorf("err = %+v", got)
	}
	if keys, _, _ := repo.List(t.Context(), apikey.Filter{}); len(keys) != 0 {
		t.Errorf("stored %v", keys)
	}
}

func TestUpdate(t *testing.T) {
	t.Parallel()
	expires := now.Add(time.Hour)
	s, repo := newService(apikey.Key{Token: apikey.Hash("sk-a"), KeyAlias: "a", UserID: "alice", ExpiresAt: &expires, Metadata: map[string]any{"x": 1}},
		apikey.Key{Token: apikey.Hash("sk-b"), KeyAlias: "b"})

	// by the key itself: only the fields given change
	got, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", UserID: new("bob"), By: "admin"})
	if err != nil || got.UserID != "bob" || got.KeyAlias != "a" || got.ExpiresAt == nil || got.UpdatedBy != "admin" ||
		got.Metadata["x"] != 1 || !got.UpdatedAt.Equal(stored) {
		t.Errorf("update user: %+v %v", got, err)
	}
	// by its hash; a duration counts from now, "" leaves it, and ClearDuration never expires
	got, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: apikey.Hash("sk-a"), Duration: new("1h")})
	if err != nil || got.ExpiresAt == nil || !got.ExpiresAt.Equal(stored.Add(time.Hour)) {
		t.Errorf("update duration: %+v %v", got, err)
	}
	got, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", Duration: new("")})
	if err != nil || got.ExpiresAt == nil || !got.ExpiresAt.Equal(stored.Add(time.Hour)) {
		t.Errorf(`duration "": %+v %v`, got, err)
	}
	got, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", ClearDuration: true})
	if err != nil || got.ExpiresAt != nil {
		t.Errorf("never expire: %+v %v", got, err)
	}
	// by its alias
	if got, err = s.Update(t.Context(), keyadmin.UpdateInput{KeyAlias: "b", Blocked: new(true)}); err != nil || !got.IsBlocked() {
		t.Errorf("update by alias: %+v %v", got, err)
	}
	if k, _ := repo.Get(t.Context(), apikey.Hash("sk-b")); !k.IsBlocked() {
		t.Error("not stored")
	}
	// its own alias again is not taken
	if _, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-b", NewKeyAlias: new("b")}); err != nil {
		t.Errorf("same alias: %v", err)
	}
	for _, tt := range []struct {
		in   keyadmin.UpdateInput
		want proxyError
	}{
		{keyadmin.UpdateInput{Key: "sk-none"}, proxyError{status: 404, typ: "not_found_error", param: "key", message: "Key not found."}},
		{keyadmin.UpdateInput{KeyAlias: "none"}, proxyError{status: 404, typ: "not_found_error", param: "key_alias", message: "Key not found. No key with key_alias='none'."}},
		{keyadmin.UpdateInput{Key: "sk-a", NewKeyAlias: new("b")}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: "Key with alias 'b' already exists. Unique key aliases across all keys are required."}},
		{keyadmin.UpdateInput{Key: "sk-a", NewKeyAlias: new("../x")}, proxyError{status: 400, typ: "bad_request_error", param: "key_alias",
			message: `Invalid key_alias: must not contain control characters (such as tab or newline) or a ".." path segment`}},
		// /key/update answers a duration it cannot read with a 400, /key/generate with a 500
		{keyadmin.UpdateInput{Key: "sk-a", Duration: new("x")}, proxyError{status: 400, typ: "invalid_request_error", message: "Invalid duration format"}},
		{keyadmin.UpdateInput{Key: "sk-a", Duration: new("45")}, proxyError{status: 400, typ: "invalid_request_error", message: "Unsupported duration unit, passed duration: 45"}},
	} {
		_, err := s.Update(t.Context(), tt.in)
		tt.want.isProxyError = true
		if got := asProxyError(err); got != tt.want {
			t.Errorf("%+v:\n got  %+v\n want %+v", tt.in, got, tt.want)
		}
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	keys := []apikey.Key{{Token: apikey.Hash("sk-a")}, {Token: apikey.Hash("sk-b"), KeyAlias: "b"}, {Token: apikey.Hash("sk-c"), KeyAlias: "c"}}
	noKeys := proxyError{status: 404, typ: "invalid_request_error", message: "{'error': 'No keys found'}", isProxyError: true}

	s, repo := newService(keys...)
	// an empty alias names no key: it does not delete every key
	for _, aliases := range [][]string{{""}, {"none"}} {
		if _, err := s.Delete(t.Context(), nil, aliases); asProxyError(err) != noKeys {
			t.Errorf("aliases %q: %v", aliases, err)
		}
	}
	if _, err := s.Delete(t.Context(), []string{"sk-none"}, nil); asProxyError(err) != noKeys {
		t.Errorf("key sk-none: %v", err)
	}
	if _, total, _ := repo.List(t.Context(), apikey.Filter{}); total != 3 {
		t.Fatalf("%d keys left", total)
	}
	// the keys found are deleted, and the answer is what was asked for
	deleted, err := s.Delete(t.Context(), []string{"sk-a", "sk-none", "sk-a"}, nil)
	if err != nil || strings.Join(deleted, ",") != "sk-a,sk-none,sk-a" {
		t.Errorf("deleted %v %v", deleted, err)
	}
	// with keys, the aliases are not read (LiteLLM's if/elif)
	deleted, err = s.Delete(t.Context(), []string{apikey.Hash("sk-c")}, []string{"b"})
	if err != nil || strings.Join(deleted, ",") != apikey.Hash("sk-c") {
		t.Errorf("deleted %v %v", deleted, err)
	}
	if _, err := repo.Get(t.Context(), apikey.Hash("sk-b")); err != nil {
		t.Error("b was deleted")
	}
	deleted, err = s.Delete(t.Context(), nil, []string{"b", "b", "none"})
	if err != nil || strings.Join(deleted, ",") != "b,b,none" {
		t.Errorf("deleted %v %v", deleted, err)
	}
	if _, total, _ := repo.List(t.Context(), apikey.Filter{}); total != 0 {
		t.Errorf("%d keys left", total)
	}
}

func TestInfo(t *testing.T) {
	t.Parallel()
	s, _ := newService(apikey.Key{Token: apikey.Hash("sk-a")})
	k, err := s.Info(t.Context(), "sk-a")
	if err != nil || k.Token != apikey.Hash("sk-a") {
		t.Errorf("info %+v %v", k, err)
	}
	want := proxyError{status: 404, typ: "not_found_error", param: "key", message: "Key not found in database", isProxyError: true}
	if _, err := s.Info(t.Context(), "sk-none"); asProxyError(err) != want {
		t.Errorf("info missing: %v", err)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	s, _ := newService(apikey.Key{Token: apikey.Hash("sk-a"), UserID: "u", CreatedAt: now}, apikey.Key{Token: apikey.Hash("sk-b"), UserID: "u", CreatedAt: now.Add(time.Second)},
		apikey.Key{Token: apikey.Hash("sk-c")})
	page, err := s.List(t.Context(), keyadmin.ListInput{Filter: apikey.Filter{UserID: "u"}, Page: 1, Size: 1})
	if err != nil || len(page.Keys) != 1 || page.Keys[0].Token != apikey.Hash("sk-b") || page.TotalCount != 2 || page.CurrentPage != 1 || page.TotalPages != 2 {
		t.Errorf("list %+v %v", page, err)
	}
	// a page past the last is empty
	if page, err := s.List(t.Context(), keyadmin.ListInput{Page: 9, Size: 10}); err != nil || len(page.Keys) != 0 || page.TotalCount != 3 || page.TotalPages != 1 {
		t.Errorf("past the last: %+v %v", page, err)
	}
	// keys here have no organization, project, agent or access group: filtering by one selects none
	if page, err := s.List(t.Context(), keyadmin.ListInput{Page: 1, Size: 10, Unmatched: true}); err != nil || len(page.Keys) != 0 || page.TotalCount != 0 {
		t.Errorf("unmatched: %+v %v", page, err)
	}
	for _, tt := range []struct {
		in   keyadmin.ListInput
		want string
	}{
		{keyadmin.ListInput{Status: "gone"}, `{'error': "Invalid status value. Supported: 'active', 'expired', 'revoked', 'deleted'."}`},
		{keyadmin.ListInput{Expires: "soon"}, `{'error': "Invalid expires value. Supported: 'active', 'expired'."}`},
		{keyadmin.ListInput{SortBy: "user_id"}, "{'error': 'Invalid sort column. Must be one of: spend, max_budget, created_at, updated_at, token, key_alias, expires, last_active, budget_reset_at, total_spend, tpm_limit, rpm_limit'}"},
		{keyadmin.ListInput{SortBy: "token", SortOrder: "up"}, "{'error': \"Invalid sort order. Must be 'asc' or 'desc'\"}"},
	} {
		tt.in.Page, tt.in.Size = 1, 10
		want := proxyError{status: 400, typ: "invalid_request_error", message: tt.want, isProxyError: true}
		if _, err := s.List(t.Context(), tt.in); asProxyError(err) != want {
			t.Errorf("%+v: %+v", tt.in, asProxyError(err))
		}
	}
	// a key's status, and the sort
	got, err := s.List(t.Context(), keyadmin.ListInput{Page: 1, Size: 10, Status: "active", SortBy: "token", SortOrder: "ASC"})
	if err != nil || len(got.Keys) != 3 || apikey.Compare(got.Keys[0], got.Keys[1], []apikey.Order{{Field: apikey.OrderToken}}) > 0 {
		t.Errorf("sorted %+v %v", got, err)
	}
	// the status "deleted" reads the deleted keys, which are not kept here
	if got, err := s.List(t.Context(), keyadmin.ListInput{Page: 1, Size: 10, Status: "deleted"}); err != nil || got.TotalCount != 0 {
		t.Errorf("deleted %+v %v", got, err)
	}
}

// racing is a repository where another writer changes a key between Get and Update.
type racing struct {
	*apikeytest.Memory
	between func()
}

func (r racing) Get(ctx context.Context, token string) (apikey.Key, error) {
	k, err := r.Memory.Get(ctx, token)
	if r.between != nil {
		r.between()
	}
	return k, err
}

func TestUpdateKeepsAConcurrentChange(t *testing.T) {
	t.Parallel()
	repo := apikeytest.New(apikey.Key{Token: apikey.Hash("sk-a"), KeyAlias: "a"})
	r := racing{Memory: repo}
	// a block lands while the alias is being changed: both stay (LiteLLM writes only the fields it is given)
	r.between = func() {
		r.between = nil
		if _, err := repo.Update(t.Context(), apikey.Hash("sk-a"), apikey.Change{Blocked: new(true)}); err != nil {
			t.Fatal(err)
		}
	}
	s := keyadmin.New(&r)
	got, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", NewKeyAlias: new("b")})
	if err != nil || got.KeyAlias != "b" || !got.IsBlocked() {
		t.Errorf("%+v %v", got, err)
	}
	// a key deleted meanwhile is not found
	r.between = func() { _, _ = repo.Delete(t.Context(), []string{apikey.Hash("sk-a")}) }
	_, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", UserID: new("u")})
	if e := asProxyError(err); e.status != 404 || e.message != "Key not found." {
		t.Errorf("deleted meanwhile: %+v %v", e, err)
	}
}

// TestCostScopesMetadataIsValidated: a key's metadata that binds cost scopes the proxy cannot read
// is refused when the key is made or changed, not when it is used.
func TestCostScopesMetadataIsValidated(t *testing.T) {
	t.Parallel()
	s, _ := newService(apikey.Key{Token: apikey.Hash("sk-my-own-key-123"), KeyAlias: "ci"})
	bad := map[string]any{"cost_scopes": map[string]any{"team": 1}}
	if _, err := s.Generate(t.Context(), keyadmin.GenerateInput{Metadata: bad}); asProxyError(err).status != 400 || asProxyError(err).param != "metadata" {
		t.Errorf("generate: %v", err)
	}
	if _, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-my-own-key-123", Metadata: bad}); asProxyError(err).status != 400 || asProxyError(err).param != "metadata" {
		t.Errorf("update: %v", err)
	}
	good := map[string]any{"cost_scopes": map[string]any{"team": "t1"}, "cost_header_keys": []any{"session"}}
	if _, err := s.Generate(t.Context(), keyadmin.GenerateInput{Metadata: good}); err != nil {
		t.Errorf("generate: %v", err)
	}
	if _, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-my-own-key-123", Metadata: good}); err != nil {
		t.Errorf("update: %v", err)
	}
}
