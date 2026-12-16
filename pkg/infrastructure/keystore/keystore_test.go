package keystore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
)

func openStore(t *testing.T, url string) *keystore.Store {
	t.Helper()
	s, err := keystore.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// a server database outlives the test: start empty
	keys, _, err := s.List(t.Context(), apikey.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	tokens := make([]string, len(keys))
	for i, k := range keys {
		tokens[i] = k.Token
	}
	if _, err := s.Delete(t.Context(), tokens); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestStore runs on SQLite, and on the databases METEOR_TEST_DATABASE_URLS lists (comma-separated
// mysql:// and postgresql:// URLs; see docker-compose.yml).
func TestStore(t *testing.T) {
	urls := []string{"sqlite://" + filepath.Join(t.TempDir(), "keys.db")}
	for u := range strings.SplitSeq(os.Getenv("METEOR_TEST_DATABASE_URLS"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			urls = append(urls, u)
		}
	}
	for _, url := range urls {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) { testStoreCRUD(t, openStore(t, url)) })
	}
}

func testStoreCRUD(t *testing.T, s *keystore.Store) {
	ctx := t.Context()
	expires := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	created := time.Date(2026, 12, 16, 10, 0, 0, 123000000, time.UTC)
	k := apikey.Key{Token: apikey.Hash("sk-a"), KeyName: "sk-...a", KeyAlias: "ci", UserID: "u1", TeamID: "t1",
		Metadata: map[string]any{"env": "prod"}, ExpiresAt: &expires, CreatedAt: created, UpdatedAt: created, CreatedBy: "admin"}
	if err := s.Create(ctx, k); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, k.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got.KeyAlias != "ci" || got.UserID != "u1" || got.TeamID != "t1" || got.Metadata["env"] != "prod" ||
		got.ExpiresAt == nil || !got.ExpiresAt.Equal(expires) || got.Blocked != nil || got.CreatedBy != "admin" || !got.CreatedAt.Equal(created) {
		t.Errorf("Get = %+v", got)
	}

	// an alias is unique
	if err := s.Create(ctx, apikey.Key{Token: apikey.Hash("sk-b"), KeyAlias: "ci"}); !errors.Is(err, apikey.ErrAliasTaken) {
		t.Errorf("duplicate alias: %v", err)
	}
	// keys without an alias do not clash
	for _, key := range []string{"sk-b", "sk-c"} {
		if err := s.Create(ctx, apikey.Key{Token: apikey.Hash(key), UserID: "u2"}); err != nil {
			t.Fatal(err)
		}
	}

	got.Blocked = new(true)
	got.KeyAlias = ""
	got.ExpiresAt = nil
	got.UpdatedBy = "admin2"
	if err := s.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Get(ctx, k.Token); !again.IsBlocked() || again.KeyAlias != "" || again.ExpiresAt != nil || again.UpdatedBy != "admin2" {
		t.Errorf("updated = %+v", again)
	}
	if err := s.Update(ctx, apikey.Key{Token: apikey.Hash("sk-none")}); !errors.Is(err, apikey.ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}

	keys, total, err := s.List(ctx, apikey.Filter{UserID: "u2"})
	if err != nil || total != 2 || len(keys) != 2 {
		t.Errorf("List u2 = %d %v %v", total, keys, err)
	}
	keys, total, _ = s.List(ctx, apikey.Filter{Limit: 1})
	if total != 3 || len(keys) != 1 {
		t.Errorf("List page = %d %v", total, keys)
	}

	deleted, err := s.Delete(ctx, []string{k.Token, apikey.Hash("sk-none")})
	if err != nil || len(deleted) != 1 || deleted[0] != k.Token {
		t.Errorf("Delete = %v %v", deleted, err)
	}
	if _, err := s.Get(ctx, k.Token); !errors.Is(err, apikey.ErrNotFound) {
		t.Errorf("Get deleted: %v", err)
	}
}

func TestOpenRejects(t *testing.T) {
	for _, url := range []string{"", "redis://localhost", "mysql://", "postgres://"} {
		if _, err := keystore.Open(context.Background(), url); err == nil {
			t.Errorf("Open(%q) succeeded", url)
		}
	}
}

func TestDSN(t *testing.T) {
	for _, tt := range []struct{ url, driver, dsn string }{
		{"sqlite://keys.db", "sqlite", "file:keys.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"},
		{"sqlite:///var/lib/keys.db", "sqlite", "file:/var/lib/keys.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"},
		{"file:keys.db?cache=shared", "sqlite", "file:keys.db?cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"},
		{"mysql://u:p%40ss@db:3306/litellm?tls=true", "mysql", "u:p@ss@tcp(db:3306)/litellm?parseTime=true&tls=true"},
		{"mysql://u@db/litellm", "mysql", "u@tcp(db:3306)/litellm?parseTime=true"},
		{"postgresql://u:p@db:5432/litellm?sslmode=disable", "pgx", "postgresql://u:p@db:5432/litellm?sslmode=disable"},
		{"postgres://u@db/litellm", "pgx", "postgres://u@db/litellm"},
	} {
		driver, dsn, err := keystore.DSN(tt.url)
		if err != nil || driver != tt.driver || dsn != tt.dsn {
			t.Errorf("DSN(%q) = %q %q %v, want %q %q", tt.url, driver, dsn, err, tt.driver, tt.dsn)
		}
	}
}

// TestListMatchesTheDomain checks that the store selects and orders keys as apikey.Filter says (the
// in-memory repository applies it directly).
func TestListMatchesTheDomain(t *testing.T) {
	urls := []string{"sqlite://" + filepath.Join(t.TempDir(), "keys.db")}
	for u := range strings.SplitSeq(os.Getenv("METEOR_TEST_DATABASE_URLS"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			urls = append(urls, u)
		}
	}
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	past, later := now.Add(-time.Hour), now.Add(time.Hour)
	at := func(i int) time.Time { return now.Add(time.Duration(i%3) * time.Minute) }
	var keys []apikey.Key
	for i, alias := range []string{"Prod-A", "prod-b", "", "dev", "", "staging-prod"} {
		k := apikey.Key{Token: apikey.Hash(fmt.Sprintf("sk-list-%d", i)), KeyAlias: alias, UserID: []string{"Alice", "bob", ""}[i%3],
			TeamID: []string{"t1", "t2"}[i%2], CreatedAt: at(i), UpdatedAt: at(i + 1)}
		switch i % 4 {
		case 1:
			k.ExpiresAt = &past
		case 2:
			k.ExpiresAt = &later
		}
		switch i {
		case 3:
			k.Blocked = new(true)
		case 4:
			k.Blocked = new(false)
		}
		keys = append(keys, k)
	}
	filters := []apikey.Filter{
		{},
		{UserID: "Alice"}, {UserID: "ali"}, {UserID: "ali", Substring: true},
		{KeyAlias: "prod", Substring: true}, {KeyAlias: "dev"}, {TeamID: "t2"},
		{KeyAliases: []string{"dev", "Prod-A", ""}}, {KeyAliases: []string{""}}, {KeyAliases: []string{}},
		{Token: keys[2].Token}, {Search: "PROD"}, {Search: keys[4].Token},
		{Status: apikey.StatusActive}, {Status: apikey.StatusExpired}, {Status: apikey.StatusRevoked},
		{Expires: apikey.StatusActive}, {Expires: apikey.StatusExpired},
		{Order: []apikey.Order{{Field: apikey.OrderExpires}}}, {Order: []apikey.Order{{Field: apikey.OrderExpires, Desc: true}}},
		{Order: []apikey.Order{{Field: apikey.OrderUpdatedAt}}}, {Order: []apikey.Order{{Field: apikey.OrderToken, Desc: true}}},
		{Offset: 2, Limit: 2},
	}
	memory := apikeytest.New(keys...)
	for _, url := range urls {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) {
			s := openStore(t, url)
			for _, k := range keys {
				if err := s.Create(t.Context(), k); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range filters {
				f.Now = now
				want, wantTotal, _ := memory.List(t.Context(), f)
				got, total, err := s.List(t.Context(), f)
				if err != nil || total != wantTotal || !slices.Equal(tokens(got), tokens(want)) {
					t.Errorf("List(%+v) = %d %v %v, want %d %v", f, total, tokens(got), err, wantTotal, tokens(want))
				}
			}
		})
	}
}

func tokens(keys []apikey.Key) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.Token[:6]
	}
	return out
}
