package keyadmin_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

var now = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func newService(keys ...apikey.Key) (*keyadmin.Service, *apikeytest.Memory) {
	repo := apikeytest.New(keys...)
	s := keyadmin.New(repo)
	s.Now = func() time.Time { return now }
	return s, repo
}

func httpStatus(err error) int {
	if e, ok := errors.AsType[*hook.HTTPError](err); ok {
		return e.StatusCode
	}
	return 0
}

func TestGenerate(t *testing.T) {
	s, repo := newService()
	got, err := s.Generate(t.Context(), keyadmin.GenerateInput{KeyAlias: "ci", UserID: "alice", TeamID: "t", Duration: "30d",
		Metadata: map[string]any{"env": "prod"}, By: "default_user_id"})
	if err != nil {
		t.Fatal(err)
	}
	// LiteLLM's key: sk- and token_urlsafe(16)
	if !strings.HasPrefix(got.Secret, "sk-") || len(got.Secret) != 3+22 {
		t.Errorf("key %q", got.Secret)
	}
	stored, err := repo.Get(t.Context(), apikey.Hash(got.Secret))
	if err != nil {
		t.Fatal(err)
	}
	want := now.AddDate(0, 0, 30)
	if stored.KeyAlias != "ci" || stored.UserID != "alice" || stored.TeamID != "t" || stored.Metadata["env"] != "prod" ||
		stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(want) || stored.KeyName != apikey.Abbreviate(got.Secret) ||
		stored.CreatedBy != "default_user_id" || stored.UpdatedBy != "default_user_id" || !stored.CreatedAt.Equal(now) {
		t.Errorf("stored %+v", stored)
	}
	if got.Key.Token != stored.Token {
		t.Errorf("returned %+v", got.Key)
	}

	// a key the caller chose
	custom, err := s.Generate(t.Context(), keyadmin.GenerateInput{Secret: "sk-my-own-key-123"})
	if err != nil || custom.Secret != "sk-my-own-key-123" || custom.Key.ExpiresAt != nil {
		t.Errorf("custom %+v %v", custom, err)
	}
	for _, tt := range []struct {
		in   keyadmin.GenerateInput
		want string
	}{
		{keyadmin.GenerateInput{Secret: "my-key"}, "Invalid key format. LiteLLM Virtual Key must start with 'sk-'. Received: ****"},
		{keyadmin.GenerateInput{Secret: "plain-key-0001"}, "Received: plai****0001"},
		{keyadmin.GenerateInput{KeyAlias: "ci"}, "Key with alias 'ci' already exists. Unique key aliases across all keys are required."},
		{keyadmin.GenerateInput{Duration: "soon"}, "Invalid duration format"},
		{keyadmin.GenerateInput{Secret: "sk-my-own-key-123"}, "already exists"},
	} {
		_, err := s.Generate(t.Context(), tt.in)
		if httpStatus(err) != 400 || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%+v: %v", tt.in, err)
		}
	}
}

func TestUpdate(t *testing.T) {
	expires := now.Add(time.Hour)
	s, repo := newService(apikey.Key{Token: apikey.Hash("sk-a"), KeyAlias: "a", UserID: "alice", ExpiresAt: &expires, Metadata: map[string]any{"x": 1}},
		apikey.Key{Token: apikey.Hash("sk-b"), KeyAlias: "b"})

	// by the key itself: only the fields given change
	got, err := s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", UserID: new("bob"), By: "admin"})
	if err != nil || got.UserID != "bob" || got.KeyAlias != "a" || got.ExpiresAt == nil || got.UpdatedBy != "admin" || got.Metadata["x"] != 1 {
		t.Errorf("update user: %+v %v", got, err)
	}
	// by its hash; a duration counts from now, and null never expires
	got, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: apikey.Hash("sk-a"), Duration: new("1h")})
	if err != nil || got.ExpiresAt == nil || !got.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Errorf("update duration: %+v %v", got, err)
	}
	got, err = s.Update(t.Context(), keyadmin.UpdateInput{Key: "sk-a", ClearDuration: true})
	if err != nil || got.ExpiresAt != nil {
		t.Errorf("never expire: %+v %v", got, err)
	}
	// by its alias
	blocked := true
	if got, err = s.Update(t.Context(), keyadmin.UpdateInput{KeyAlias: "b", Blocked: &blocked}); err != nil || !got.Blocked {
		t.Errorf("update by alias: %+v %v", got, err)
	}
	stored, _ := repo.Get(t.Context(), apikey.Hash("sk-b"))
	if !stored.Blocked {
		t.Error("not stored")
	}
	for _, tt := range []struct {
		in   keyadmin.UpdateInput
		code int
	}{
		{keyadmin.UpdateInput{}, 400},
		{keyadmin.UpdateInput{Key: "sk-none"}, 404},
		{keyadmin.UpdateInput{KeyAlias: "none"}, 404},
		{keyadmin.UpdateInput{Key: "sk-a", NewKeyAlias: new("b")}, 400},
		{keyadmin.UpdateInput{Key: "sk-a", Duration: new("x")}, 400},
	} {
		if _, err := s.Update(t.Context(), tt.in); httpStatus(err) != tt.code {
			t.Errorf("%+v: %v", tt.in, err)
		}
	}
}

func TestDelete(t *testing.T) {
	s, repo := newService(apikey.Key{Token: apikey.Hash("sk-a")}, apikey.Key{Token: apikey.Hash("sk-b"), KeyAlias: "b"}, apikey.Key{Token: apikey.Hash("sk-c")})
	// nothing is deleted unless every key is found
	_, err := s.Delete(t.Context(), []string{"sk-a", "sk-none"}, nil)
	if httpStatus(err) != 400 || !strings.Contains(err.Error(), "Not all keys passed in were deleted.") {
		t.Errorf("partial: %v", err)
	}
	if _, err := repo.Get(t.Context(), apikey.Hash("sk-a")); err != nil {
		t.Error("sk-a was deleted")
	}
	deleted, err := s.Delete(t.Context(), []string{"sk-a", apikey.Hash("sk-c")}, []string{"b"})
	if err != nil || len(deleted) != 3 || deleted[0] != "sk-a" || deleted[2] != "b" {
		t.Errorf("deleted %v %v", deleted, err)
	}
	if _, total, _ := repo.List(t.Context(), apikey.Filter{}); total != 0 {
		t.Errorf("%d keys left", total)
	}
	if _, err := s.Delete(t.Context(), nil, nil); httpStatus(err) != 400 {
		t.Errorf("no keys: %v", err)
	}
}

func TestInfoAndList(t *testing.T) {
	s, _ := newService(apikey.Key{Token: apikey.Hash("sk-a"), UserID: "u"}, apikey.Key{Token: apikey.Hash("sk-b"), UserID: "u"}, apikey.Key{Token: apikey.Hash("sk-c")})
	k, err := s.Info(t.Context(), "sk-a")
	if err != nil || k.Token != apikey.Hash("sk-a") {
		t.Errorf("info %+v %v", k, err)
	}
	if _, err := s.Info(t.Context(), "sk-none"); httpStatus(err) != 404 {
		t.Errorf("info missing: %v", err)
	}
	page, err := s.List(t.Context(), apikey.Filter{UserID: "u"}, 1, 1)
	if err != nil || len(page.Keys) != 1 || page.TotalCount != 2 || page.CurrentPage != 1 || page.TotalPages != 2 {
		t.Errorf("list %+v %v", page, err)
	}
	if _, err := s.List(t.Context(), apikey.Filter{}, 0, 10); httpStatus(err) != 400 {
		t.Errorf("page 0: %v", err)
	}
	if _, err := s.List(t.Context(), apikey.Filter{}, 1, 101); httpStatus(err) != 400 {
		t.Errorf("size 101: %v", err)
	}
}
