package keystore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// storeURLs are SQLite, and the databases METEOR_TEST_DATABASE_URLS lists (comma-separated mysql://
// and postgresql:// URLs; see docker-compose.yml).
func storeURLs(t *testing.T) []string {
	urls := []string{"sqlite://" + filepath.Join(t.TempDir(), "keys.db")}
	for u := range strings.SplitSeq(os.Getenv("METEOR_TEST_DATABASE_URLS"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			urls = append(urls, u)
		}
	}
	return urls
}

func TestStore(t *testing.T) {
	for _, url := range storeURLs(t) {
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
	// the fields hold apikey.MaxFieldLength characters, not bytes
	wide := strings.Repeat("é", apikey.MaxFieldLength)
	if err := s.Create(ctx, apikey.Key{Token: apikey.Hash("sk-wide"), KeyAlias: wide, UserID: wide, TeamID: wide}); err != nil {
		t.Errorf("%d two-byte characters: %v", apikey.MaxFieldLength, err)
	} else if got, _ := s.Get(ctx, apikey.Hash("sk-wide")); got.KeyAlias != wide || got.UserID != wide {
		t.Errorf("wide fields came back as %q", got.KeyAlias)
	}
	if _, err := s.Delete(ctx, []string{apikey.Hash("sk-wide")}); err != nil {
		t.Fatal(err)
	}
	// keys without an alias do not clash
	for _, key := range []string{"sk-b", "sk-c"} {
		if err := s.Create(ctx, apikey.Key{Token: apikey.Hash(key), UserID: "u2"}); err != nil {
			t.Fatal(err)
		}
	}

	updatedAt := created.Add(time.Hour)
	upd, err := s.Update(ctx, k.Token, apikey.Change{Blocked: new(true), KeyAlias: new(""), ClearExpiresAt: true, UpdatedAt: updatedAt, UpdatedBy: "admin2"})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := s.Get(ctx, k.Token)
	for _, k := range []apikey.Key{upd, again} {
		// only the change is written
		if !k.IsBlocked() || k.KeyAlias != "" || k.ExpiresAt != nil || k.UpdatedBy != "admin2" || !k.UpdatedAt.Equal(updatedAt) ||
			k.UserID != "u1" || k.Metadata["env"] != "prod" || k.CreatedBy != "admin" {
			t.Errorf("updated = %+v", k)
		}
	}
	// each list of the object permission is written on its own; an empty one is kept as set
	if again.ObjectPermission.Set() {
		t.Errorf("object permission of a key without one: %+v", again.ObjectPermission)
	}
	granted := apikey.Key{Token: apikey.Hash("sk-granted"), ObjectPermission: apikey.ObjectPermission{VectorStores: []string{"vs_a", "vs_b"}}}
	if err := s.Create(ctx, granted); err != nil {
		t.Fatal(err)
	}
	for _, p := range []apikey.ObjectPermission{{}, {Files: []string{"file-a"}}, {VectorStores: []string{}}} {
		if _, err := s.Update(ctx, granted.Token, apikey.Change{ObjectPermission: p, UpdatedAt: updatedAt}); err != nil {
			t.Fatal(err)
		}
		granted = apikey.Change{ObjectPermission: p}.Apply(granted)
		if got, err := s.Get(ctx, granted.Token); err != nil || !reflect.DeepEqual(got.ObjectPermission, granted.ObjectPermission) {
			t.Errorf("object permission = %#v %v, want %#v", got.ObjectPermission, err, granted.ObjectPermission)
		}
	}
	if _, err := s.Delete(ctx, []string{granted.Token}); err != nil {
		t.Fatal(err)
	}
	// far expiries are kept, to the millisecond (MySQL's TIMESTAMP ends in 2038)
	for _, at := range []time.Time{time.Date(2100, 1, 2, 3, 4, 5, 6000000, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)} {
		if got, err := s.Update(ctx, k.Token, apikey.Change{ExpiresAt: &at, UpdatedAt: updatedAt}); err != nil || !got.ExpiresAt.Equal(at) {
			t.Errorf("expires %v: %v %v", at, got.ExpiresAt, err)
		}
		if got, _ := s.Get(ctx, k.Token); got.ExpiresAt == nil || !got.ExpiresAt.Equal(at) {
			t.Errorf("stored expires %v: %v", at, got.ExpiresAt)
		}
	}
	if _, err := s.Update(ctx, apikey.Hash("sk-none"), apikey.Change{UpdatedAt: updatedAt}); !errors.Is(err, apikey.ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
	// aliases, users and teams are told apart by case on every database, as on LiteLLM's Postgres
	if _, err := s.Update(ctx, apikey.Hash("sk-b"), apikey.Change{KeyAlias: new("Mixed"), UserID: new("U2"), UpdatedAt: updatedAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, apikey.Hash("sk-c"), apikey.Change{KeyAlias: new("mixed"), UpdatedAt: updatedAt}); err != nil {
		t.Errorf("alias differing in case: %v", err)
	}
	if got, total, _ := s.List(ctx, apikey.Filter{UserID: "u2"}); total != 1 || got[0].Token != apikey.Hash("sk-c") {
		t.Errorf("user u2 = %v", tokens(got))
	}
	if got, total, _ := s.List(ctx, apikey.Filter{KeyAliases: []string{"mixed"}}); total != 1 || got[0].Token != apikey.Hash("sk-c") {
		t.Errorf("alias mixed = %v", tokens(got))
	}
	if _, err := s.Update(ctx, apikey.Hash("sk-c"), apikey.Change{UserID: new("u2"), UpdatedAt: updatedAt}); err != nil {
		t.Fatal(err)
	}

	keys, total, err := s.List(ctx, apikey.Filter{UserID: "u2"})
	if err != nil || total != 1 || len(keys) != 1 {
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

// TestConcurrentWrites writes from many goroutines at once: SQLite makes writers wait for each other
// instead of failing with SQLITE_BUSY.
// TestObjectPermissionIsMigrated opens a database whose keys have no columns for the object permission yet.
func TestObjectPermissionIsMigrated(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, dsn, err := keystore.DSN(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(driver, func(t *testing.T) {
			k := apikey.Key{Token: apikey.Hash("sk-old"), KeyAlias: "old"}
			if err := openStore(t, url).Create(t.Context(), k); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			for _, column := range []string{"vector_stores", "files"} {
				if _, err := db.ExecContext(t.Context(), "ALTER TABLE api_keys DROP COLUMN "+column); err != nil {
					t.Fatal(err)
				}
			}
			s, err := keystore.Open(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if got, err := s.Get(t.Context(), k.Token); err != nil || got.KeyAlias != "old" || got.ObjectPermission.Set() {
				t.Errorf("a key of before = %+v %v", got, err)
			}
			p := apikey.ObjectPermission{VectorStores: []string{"vs_a"}}
			if got, err := s.Update(t.Context(), k.Token, apikey.Change{ObjectPermission: p, UpdatedAt: time.Now()}); err != nil || !reflect.DeepEqual(got.ObjectPermission, p) {
				t.Errorf("granted = %+v %v", got.ObjectPermission, err)
			}
		})
	}
}

// TestPrismaURL opens PostgreSQL with the URL LiteLLM gives Prisma: the keys go to the schema it names.
func TestPrismaURL(t *testing.T) {
	for _, url := range storeURLs(t) {
		if !strings.HasPrefix(url, "postgres") {
			continue
		}
		sep := "?"
		if strings.Contains(url, "?") {
			sep = "&"
		}
		schema := fmt.Sprintf("meteor_prisma_%d", time.Now().UnixNano())
		t.Cleanup(func() {
			db, err := sql.Open("pgx", url)
			if err == nil {
				_, err = db.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
				_ = db.Close()
			}
			if err != nil {
				t.Errorf("drop the schema: %v", err)
			}
		})
		s := openStore(t, url+sep+"schema="+schema+"&connection_limit=3&pgbouncer=true&pool_timeout=10&socket_timeout=5&statement_cache_size=0")
		testStoreCRUD(t, s)
		only := apikey.Hash("sk-" + schema)
		if err := s.Create(t.Context(), apikey.Key{Token: only}); err != nil {
			t.Fatal(err)
		}
		public, err := keystore.Open(t.Context(), url)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = public.Close() }()
		if _, err := public.Get(t.Context(), only); !errors.Is(err, apikey.ErrNotFound) {
			t.Errorf("the key is in the public schema too: %v", err)
		}
	}
}

// envOpen and envStart make this test binary one of the processes of TestConcurrentOpen: the database to
// open, and when (Unix nanoseconds).
const (
	envOpen  = "METEOR_TEST_OPEN_DATABASE"
	envStart = "METEOR_TEST_OPEN_AT"
)

func TestOpenAsProcess(t *testing.T) {
	url := os.Getenv(envOpen)
	if url == "" {
		t.Skip("run by TestConcurrentOpen")
	}
	at, err := strconv.ParseInt(os.Getenv(envStart), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.Unix(0, at)))
	s, err := keystore.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, _, err := s.List(t.Context(), apikey.Filter{}); err != nil {
		t.Fatal(err)
	}
}

// Processes that start at the same moment on a new database all open it: one makes a table while the others
// are about to.
func TestConcurrentOpen(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) {
			for round := range 3 {
				env := append(os.Environ(), envOpen+"="+newDatabase(t, driver, url, round),
					fmt.Sprintf("%s=%d", envStart, time.Now().Add(500*time.Millisecond).UnixNano()))
				var wg sync.WaitGroup
				for range 6 {
					wg.Go(func() {
						cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOpenAsProcess$")
						cmd.Env = env
						if out, err := cmd.CombinedOutput(); err != nil {
							t.Errorf("round %d: %v\n%s", round, err, out)
						}
					})
				}
				wg.Wait()
			}
		})
	}
}

// A migration that waited in vain for another process's lock is tried again with a connection that can migrate.
func TestOpenWaitsForLock(t *testing.T) {
	url := newDatabase(t, "sqlite", "", 0)
	driver, dsn, err := keystore.DSN(url)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(5300*time.Millisecond, func() { _ = tx.Rollback() })
	s, err := keystore.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
}

// newDatabase is the URL of an empty database of its own (a schema on PostgreSQL) next to the one at url.
func newDatabase(t *testing.T, driver, url string, i int) string {
	t.Helper()
	if driver == "sqlite" {
		return "sqlite://" + filepath.Join(t.TempDir(), "new.db")
	}
	name := fmt.Sprintf("concurrent_open_%d", i)
	d, dsn, err := keystore.DSN(url)
	if err != nil {
		t.Fatal(err)
	}
	drop, u := "DROP SCHEMA IF EXISTS "+name+" CASCADE", url+"&schema="+name
	if !strings.Contains(url, "?") {
		u = url + "?schema=" + name
	}
	create := ""
	if driver == "mysql" {
		drop, create = "DROP DATABASE IF EXISTS "+name, "CREATE DATABASE "+name
		base, query, _ := strings.Cut(url, "?")
		u = base[:strings.LastIndex(base, "/")+1] + name + "?" + query
	}
	run := func(ctx context.Context, statements ...string) {
		db, err := sql.Open(d, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		for _, stmt := range statements {
			if stmt == "" {
				continue
			}
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				t.Errorf("%s: %v", stmt, err)
			}
		}
	}
	run(t.Context(), drop, create)
	t.Cleanup(func() { run(context.Background(), drop) })
	return u
}

func TestConcurrentWrites(t *testing.T) {
	urls := append(storeURLs(t), "sqlite://:memory:")
	for _, url := range urls {
		driver, _, _ := keystore.DSN(url)
		if strings.Contains(url, ":memory:") {
			driver += "-memory"
		}
		t.Run(driver, func(t *testing.T) {
			s := openStore(t, url)
			ctx := t.Context()
			const n = 16
			var wg sync.WaitGroup
			errs := make(chan error, n*4)
			for i := range n {
				wg.Go(func() {
					token := apikey.Hash(fmt.Sprintf("sk-concurrent-%d", i))
					errs <- s.Create(ctx, apikey.Key{Token: token, KeyAlias: fmt.Sprintf("c%d", i)})
					_, err := s.Update(ctx, token, apikey.Change{Blocked: new(true), UpdatedAt: time.Now()})
					errs <- err
					_, _, err = s.List(ctx, apikey.Filter{})
					errs <- err
					_, err = s.Delete(ctx, []string{token})
					errs <- err
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestOpenNeverShowsThePassword(t *testing.T) {
	for _, url := range []string{
		"root:s3cret@tcp(127.0.0.1:3306)/db", "mysql://root:s3cret@tcp(127.0.0.1:3306)/db", "user:s3cret@host/db",
		"postgresql://u:s3cret@127.0.0.1:1/db?sslmode=bogus", "postgresql://u:s3cret@db/x?sslidentity=id.p12&sslpassword=s3cret",
		"postgresql://127.0.0.1:12/s3cret@127.0.0.1:1/db", "mysql://127.0.0.1:12/s3cret@127.0.0.1:1/db", // u:12/s3cret@...
		"postgresql://127.0.0.1:12/s3cret#x@127.0.0.1:1/db", "postgresql://127.0.0.1:12/s3cret?x@127.0.0.1:1/db", "postgresql://127.0.0.1:12/s3cret?x=y@127.0.0.1:1/db",
		"postgresql://127.0.0.1:12/s3cret?x&y@127.0.0.1:1/db", "mysql://127.0.0.1:12/s3cret#x@127.0.0.1:1/db", "mysql://127.0.0.1:12/s3cret?x=y@127.0.0.1:1/db",
	} {
		_, err := keystore.Open(t.Context(), url)
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("Open(%q): %v", url, err)
		}
	}
}

// An @ in the query, which may end a password, is told as the cause.
func TestOpenTellsOfAnAtInTheQuery(t *testing.T) {
	for url, told := range map[string]bool{
		"postgresql://db:5432/litellm?application_name=me@s3cret": true, "mysql://db/litellm?x=me@s3cret": true,
		"postgresql://db:12/s3cret@db/litellm": false,
	} {
		_, err := keystore.Open(t.Context(), url)
		if err == nil || strings.Contains(err.Error(), "query has an @") != told || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("Open(%q): %v", url, err)
		}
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
		{"sqlite://keys.db", "sqlite", "file:keys.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_journal_mode=WAL&_txlock=immediate"},
		{"sqlite:///var/lib/keys.db", "sqlite", "file:/var/lib/keys.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_journal_mode=WAL&_txlock=immediate"},
		{"file:keys.db?cache=shared", "sqlite", "file:keys.db?cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_journal_mode=WAL&_txlock=immediate"},
		{"mysql://u:p%40ss@db:3306/litellm?tls=true", "mysql", "u:p@ss@tcp(db:3306)/litellm?parseTime=true&tls=true"},
		{"mysql://u@db/litellm", "mysql", "u@tcp(db:3306)/litellm?parseTime=true"},
		{"postgresql://u:p@db:5432/litellm?sslmode=disable", "pgx", "postgresql://u:p@db:5432/litellm?sslmode=disable"},
		{"postgres://u@db/litellm", "pgx", "postgres://u@db/litellm"},
		{"sqlite://:memory:", "sqlite", "file::memory:?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"},
		// the URL LiteLLM gives Prisma: Prisma's parameters are not the server's
		{"postgresql://u:p@db:5432/litellm?schema=litellm&connection_limit=5&pool_timeout=10&socket_timeout=5&statement_cache_size=0&sslmode=require",
			"pgx", "postgresql://u:p@db:5432/litellm?search_path=litellm&sslmode=require"},
		{"postgresql://u:p@db/litellm?sslcert=%2Fca.pem&sslaccept=strict&pgbouncer=true", "pgx",
			"postgresql://u:p@db/litellm?default_query_exec_mode=simple_protocol&sslrootcert=%2Fca.pem"},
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
	urls := storeURLs(t)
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
