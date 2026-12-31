// Package keystore stores the virtual keys in SQLite, MySQL or PostgreSQL with ent. The schema is
// created and migrated when the store opens.
package keystore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib" // the pgx driver of database/sql
	"modernc.org/sqlite"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/predicate"
	entvirtualkey "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/virtualkey"
)

// Store is an apikey.Repository in a database.
type Store struct {
	client *ent.Client
	// driver is the client's, for the statements ent does not write
	driver *entsql.Driver
	// pruned is when the IDs of old spend batches were last deleted (Unix nanoseconds)
	pruned atomic.Int64
}

var _ apikey.Repository = (*Store)(nil)

// Open connects to the database at databaseURL (sqlite://path, file:path, mysql://user:pass@host:port/db
// or postgres[ql]://..., also as LiteLLM gives it to Prisma) and migrates its schema.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	t, err := parse(databaseURL)
	if err != nil {
		return nil, err
	}
	return migrate(ctx, func() (*Store, error) { return open(ctx, t) })
}

// migrations is how often a migration is tried, at most, and migrationTime when it is not tried again (SQLite waits
// 5 s for a lock).
const (
	migrations    = 20
	migrationTime = 15 * time.Second
)

// migrate opens the database, which creates the tables and columns it lacks. Processes that start together on one
// each find the same ones missing, and all but the first to make one fail: they look again at what is missing then, with
// a new connection (a failed migration leaves SQLite's without the foreign keys the next one needs). A lock would need a
// connection that keeps its session, which PgBouncer does not give.
func migrate(ctx context.Context, open func() (*Store, error)) (*Store, error) {
	start := time.Now()
	for try := 1; ; try++ {
		s, err := open()
		if err == nil || errors.As(err, new(unreachableError)) || try == migrations || time.Since(start) > migrationTime {
			return s, err
		}
		if !pause(ctx, try) {
			return nil, err
		}
	}
}

// pause waits before what failed try times is tried again, a random time so that those who failed together do not meet
// again. It is false when ctx ended.
func pause(ctx context.Context, try int) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(rand.N(time.Duration(min(try, 5)) * 20 * time.Millisecond)):
		return true
	}
}

// unreachableError is a database that cannot be connected to, which another try does not change.
type unreachableError struct{ error }

func (e unreachableError) Unwrap() error { return e.error }

func open(ctx context.Context, t target) (_ *Store, err error) {
	db, err := sql.Open(t.driver, t.dsn)
	if err != nil {
		return nil, unreachableError{fmt.Errorf("open the database: %w", err)}
	}
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	if t.maxOpen > 0 {
		db.SetMaxOpenConns(t.maxOpen)
	}
	if err := db.PingContext(ctx); err != nil {
		err = fmt.Errorf("connect to the database: %w", err)
		if _, isSQLite := errors.AsType[*sqlite.Error](err); isSQLite {
			// busy: another process switches the new file to WAL
			return nil, err
		}
		return nil, unreachableError{err}
	}
	if t.schema != "" {
		// Prisma creates the schema it is given; search_path names it for the tables
		if _, err := db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+quoteIdent(t.schema)); err != nil {
			return nil, fmt.Errorf("create the schema %q: %w", t.schema, err)
		}
	}
	drv := entsql.OpenDB(dialects[t.driver], db)
	client := ent.NewClient(ent.Driver(drv))
	if err := client.Schema.Create(ctx); err != nil {
		return nil, fmt.Errorf("migrate the database: %w", err)
	}
	return &Store{client: client, driver: drv}, nil
}

var dialects = map[string]string{"sqlite": dialect.SQLite, "mysql": dialect.MySQL, "pgx": dialect.Postgres}

// sqlitePragmas are the connection settings of SQLite: ent's migration needs foreign keys; a writer
// waits for another instead of failing, and takes the write lock when its transaction begins (a
// transaction that reads first could not take it later); readers do not wait for a writer (WAL).
var sqlitePragmas = []string{"_pragma=foreign_keys(1)", "_pragma=busy_timeout(5000)", "_journal_mode=WAL", "_txlock=immediate"}

// target is where a database URL connects.
type target struct {
	driver, dsn string
	// maxOpen limits the connections when above 0
	maxOpen int
	// schema is a PostgreSQL schema to create
	schema string
}

// DSN is the database/sql driver and data source name of a database URL.
func DSN(databaseURL string) (driver, dsn string, err error) {
	t, err := parse(databaseURL)
	return t.driver, t.dsn, err
}

func parse(databaseURL string) (target, error) {
	scheme, rest, found := strings.Cut(databaseURL, "://")
	switch {
	case strings.HasPrefix(databaseURL, "file:"):
		return sqliteTarget(databaseURL), nil
	case scheme == "sqlite" || scheme == "sqlite3":
		if rest == "" {
			return target{}, errors.New("database_url: a sqlite URL needs a path (sqlite://path/to/file.db)")
		}
		return sqliteTarget("file:" + rest), nil
	case scheme == "mysql":
		dsn, err := mysqlDSN(databaseURL)
		return target{driver: "mysql", dsn: dsn}, err
	case scheme == "postgres" || scheme == "postgresql":
		return postgresTarget(databaseURL)
	case found:
		return target{}, fmt.Errorf("database_url: %s:// is not sqlite://, file:, mysql:// or postgresql://", redact(scheme))
	}
	// never shown: what is not a URL may be a DSN with its password where a URL has none
	return target{}, errors.New("database_url is not a sqlite://, file:, mysql:// or postgresql:// URL " +
		"(a MySQL DSN such as user:pass@tcp(host:3306)/db is written mysql://user:pass@host:3306/db)")
}

// sqliteTarget is the SQLite database of a file: DSN. An in-memory database is one connection: each
// connection would have a database of its own.
func sqliteTarget(dsn string) target {
	path, query, _ := strings.Cut(strings.TrimPrefix(dsn, "file:"), "?")
	memory := path == ":memory:" || slices.Contains(strings.Split(query, "&"), "mode=memory")
	pragmas := sqlitePragmas
	if memory {
		pragmas = slices.DeleteFunc(slices.Clone(pragmas), func(p string) bool { return strings.HasPrefix(p, "_journal_mode=") })
		return target{driver: "sqlite", dsn: withQuery(dsn, pragmas...), maxOpen: 1}
	}
	return target{driver: "sqlite", dsn: withQuery(dsn, pragmas...)}
}

// postgresTarget is the PostgreSQL database of a URL. LiteLLM gives the URL to Prisma, whose
// parameters (https://www.prisma.io/docs/orm/overview/databases/postgresql) are not the server's:
// pgx would send them to the server, which refuses them.
func postgresTarget(databaseURL string) (target, error) {
	u, err := url.Parse(databaseURL)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" || misread(databaseURL, u) {
		return target{}, errors.New("database_url: a PostgreSQL URL needs a host and a database (postgresql://user:pass@host:5432/db); " + encoded(u))
	}
	t := target{driver: "pgx"}
	if u.RawQuery == "" {
		t.dsn = databaseURL
		return t, nil
	}
	q := u.Query()
	if q.Has("sslidentity") {
		return target{}, errors.New("database_url: sslidentity (a PKCS#12 client certificate) is not supported: give the certificate and its key as sslcert's PEM files with sslkey")
	}
	if v := q.Get("schema"); v != "" {
		t.schema = v
		q.Set("search_path", v)
	}
	if v := q.Get("connection_limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return target{}, fmt.Errorf("database_url: connection_limit %q is not a number above 0", v)
		}
		t.maxOpen = n
	}
	if v := q.Get("pgbouncer"); v == "true" {
		// no prepared statements, which PgBouncer's transaction pooling cannot keep
		q.Set("default_query_exec_mode", "simple_protocol")
	}
	if v := q.Get("sslcert"); v != "" && !q.Has("sslkey") {
		// Prisma's sslcert is the server's CA certificate; libpq's is the client's
		q.Set("sslrootcert", v)
		q.Del("sslcert")
	}
	for _, prisma := range []string{"schema", "connection_limit", "pgbouncer", "pool_timeout", "socket_timeout", "statement_cache_size", "sslaccept", "sslpassword"} {
		q.Del(prisma)
	}
	u.RawQuery = q.Encode()
	t.dsn = u.String()
	return t, nil
}

// encoded is what the URL u, nil when it cannot be read, lacks.
func encoded(u *url.URL) string {
	if u != nil && strings.Contains(u.RawQuery, "@") {
		return "its query has an @, which is written %40 there, or a ? before it is a part of the password, which is written %3F"
	}
	return "a /, @, ? or # of the password or the database's name is percent-encoded (%2F, %40, %3F, %23)"
}

// misread is whether u, the URL s, may hold a part of the password in its path, whose end is the @ of the user info: that
// of postgres://user:12/3@host/db is /3@host/db, and the errors of a connection name the database. A # or a ? after the /
// ends the path before the @.
func misread(s string, u *url.URL) bool {
	name, _, _ := strings.Cut(u.RawQuery, "=")
	if strings.Contains(u.EscapedPath(), "@") || strings.Contains(s, "#") || strings.Contains(name, "@") {
		return true
	}
	q := u.Query()
	return u.User == nil && strings.Contains(u.RawQuery, "@") && !q.Has("user") && !q.Has("password")
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func withQuery(dsn string, params ...string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(params, "&")
}

// mysqlDSN turns mysql://user:pass@host:port/db?params into the driver's user:pass@tcp(host:port)/db?params.
func mysqlDSN(databaseURL string) (string, error) {
	u, err := url.Parse(databaseURL)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" || misread(databaseURL, u) {
		return "", errors.New("database_url: a MySQL URL needs a host and a database (mysql://user:pass@host:3306/db); " + encoded(u))
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "3306")
	}
	raw := fmt.Sprintf("tcp(%s)/%s", host, strings.Trim(u.Path, "/"))
	if u.RawQuery != "" {
		raw += "?" + u.RawQuery
	}
	cfg, err := mysql.ParseDSN(raw)
	if err != nil {
		return "", fmt.Errorf("database_url: %w", err)
	}
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.ParseTime = true
	return cfg.FormatDSN(), nil
}

// redact is a scheme as it can be shown: at most a short word.
func redact(scheme string) string {
	if len(scheme) > 16 || strings.ContainsAny(scheme, ":@/") {
		return "(the scheme)"
	}
	return strconv.Quote(scheme)
}

// Close closes the database.
func (s *Store) Close() error {
	return s.client.Close()
}

// Create stores a new key.
func (s *Store) Create(ctx context.Context, k apikey.Key) error {
	q := s.client.VirtualKey.Create().
		SetID(k.Token).
		SetKeyName(k.KeyName).
		SetNillableKeyAlias(nonEmpty(k.KeyAlias)).
		SetUserID(k.UserID).
		SetTeamID(k.TeamID).
		SetNillableExpiresAt(utc(k.ExpiresAt)).
		SetNillableBlocked(k.Blocked).
		SetCreatedAt(orNow(k.CreatedAt)).
		SetUpdatedAt(orNow(k.UpdatedAt)).
		SetCreatedBy(k.CreatedBy).
		SetUpdatedBy(k.UpdatedBy)
	if k.Metadata != nil {
		q.SetMetadata(k.Metadata)
	}
	if v := k.ObjectPermission.VectorStores; v != nil {
		q.SetVectorStores(v)
	}
	if v := k.ObjectPermission.Files; v != nil {
		q.SetFiles(v)
	}
	return storeError(q.Exec(ctx))
}

// orNow is t in UTC, or now for a time not set: every database stores it (MySQL refuses year 0).
func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

// Get returns the key with the token.
func (s *Store) Get(ctx context.Context, token string) (apikey.Key, error) {
	row, err := s.client.VirtualKey.Get(ctx, token)
	if err != nil {
		return apikey.Key{}, storeError(err)
	}
	return toKey(row), nil
}

// Update writes the change to the key with the token, and only the change: a write to another
// field at the same time is kept.
func (s *Store) Update(ctx context.Context, token string, c apikey.Change) (apikey.Key, error) {
	q := s.client.VirtualKey.UpdateOneID(token).
		SetUpdatedAt(orNow(c.UpdatedAt)).
		SetUpdatedBy(c.UpdatedBy).
		SetNillableUserID(c.UserID).
		SetNillableTeamID(c.TeamID).
		SetNillableBlocked(c.Blocked)
	switch {
	case c.KeyAlias == nil:
	case *c.KeyAlias == "":
		q.ClearKeyAlias()
	default:
		q.SetKeyAlias(*c.KeyAlias)
	}
	switch {
	case c.ClearExpiresAt:
		q.ClearExpiresAt()
	case c.ExpiresAt != nil:
		q.SetExpiresAt(c.ExpiresAt.UTC())
	}
	if c.Metadata != nil {
		q.SetMetadata(c.Metadata)
	}
	if v := c.ObjectPermission.VectorStores; v != nil {
		q.SetVectorStores(v)
	}
	if v := c.ObjectPermission.Files; v != nil {
		q.SetFiles(v)
	}
	row, err := q.Save(ctx)
	if err != nil {
		return apikey.Key{}, storeError(err)
	}
	return toKey(row), nil
}

// Delete removes the keys with the tokens and returns those that were stored. Each is a delete of
// its own, so that no transaction reads before it writes (SQLite would refuse to upgrade its lock).
func (s *Store) Delete(ctx context.Context, tokens []string) ([]string, error) {
	var deleted []string
	for _, token := range slices.Compact(slices.Sorted(slices.Values(tokens))) {
		n, err := s.client.VirtualKey.Delete().Where(entvirtualkey.ID(token)).Exec(ctx)
		if err != nil {
			return deleted, err
		}
		if n > 0 {
			deleted = append(deleted, token)
		}
	}
	return deleted, nil
}

// List returns the keys the filter selects, in its order, and how many there are in all.
func (s *Store) List(ctx context.Context, f apikey.Filter) ([]apikey.Key, int, error) {
	q := s.client.VirtualKey.Query().Where(where(f)...)
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	order := f.Order
	if len(order) == 0 {
		order = apikey.DefaultOrder
	}
	// ties are broken by token
	for _, o := range append(slices.Clone(order), apikey.Order{Field: apikey.OrderToken}) {
		q.Order(orderBy(o)...)
	}
	q.Offset(f.Offset)
	if f.Limit > 0 {
		q.Limit(f.Limit)
	}
	rows, err := q.All(ctx)
	if err != nil {
		return nil, 0, err
	}
	keys := make([]apikey.Key, len(rows))
	for i, row := range rows {
		keys[i] = toKey(row)
	}
	return keys, total, nil
}

// where is the filter as predicates: what apikey.Filter.Matches selects.
func where(f apikey.Filter) []predicate.VirtualKey {
	var ps []predicate.VirtualKey
	if f.UserID != "" {
		ps = append(ps, ifSubstring(f.Substring, entvirtualkey.UserID, entvirtualkey.UserIDContainsFold)(f.UserID))
	}
	if f.KeyAlias != "" {
		ps = append(ps, ifSubstring(f.Substring, entvirtualkey.KeyAlias, entvirtualkey.KeyAliasContainsFold)(f.KeyAlias))
	}
	if f.TeamID != "" {
		ps = append(ps, entvirtualkey.TeamID(f.TeamID))
	}
	if f.KeyAliases != nil {
		// an empty alias is stored as none: it names no key
		ps = append(ps, entvirtualkey.KeyAliasIn(slices.DeleteFunc(slices.Clone(f.KeyAliases), func(a string) bool { return a == "" })...))
	}
	if f.Token != "" {
		ps = append(ps, entvirtualkey.ID(f.Token))
	}
	if f.Search != "" {
		ps = append(ps, entvirtualkey.Or(entvirtualkey.ID(f.Search), entvirtualkey.KeyAliasContainsFold(f.Search)))
	}
	notBlocked := entvirtualkey.Or(entvirtualkey.BlockedIsNil(), entvirtualkey.Blocked(false))
	expired := entvirtualkey.And(entvirtualkey.ExpiresAtNotNil(), entvirtualkey.ExpiresAtLT(f.Now))
	notExpired := entvirtualkey.Or(entvirtualkey.ExpiresAtIsNil(), entvirtualkey.ExpiresAtGTE(f.Now))
	switch f.Status {
	case apikey.StatusRevoked:
		ps = append(ps, entvirtualkey.Blocked(true))
	case apikey.StatusExpired:
		ps = append(ps, notBlocked, expired)
	case apikey.StatusActive:
		ps = append(ps, notBlocked, notExpired)
	}
	switch f.Expires {
	case apikey.StatusExpired:
		ps = append(ps, expired)
	case apikey.StatusActive:
		ps = append(ps, notExpired)
	}
	return ps
}

func ifSubstring(substring bool, exact, contains func(string) predicate.VirtualKey) func(string) predicate.VirtualKey {
	if substring {
		return contains
	}
	return exact
}

// orderBy is the ordering of o: by a column, and keys that never expire last.
func orderBy(o apikey.Order) []entvirtualkey.OrderOption {
	dir := entsql.OrderAsc()
	if o.Desc {
		dir = entsql.OrderDesc()
	}
	switch o.Field {
	case apikey.OrderCreatedAt:
		return []entvirtualkey.OrderOption{entvirtualkey.ByCreatedAt(dir)}
	case apikey.OrderUpdatedAt:
		return []entvirtualkey.OrderOption{entvirtualkey.ByUpdatedAt(dir)}
	case apikey.OrderKeyAlias:
		return []entvirtualkey.OrderOption{entvirtualkey.ByKeyAlias(dir)}
	case apikey.OrderExpires:
		// NULLS LAST, which MySQL does not have
		nullsLast := func(s *entsql.Selector) { s.OrderExpr(entsql.Expr(s.C(entvirtualkey.FieldExpiresAt) + " IS NULL")) }
		return []entvirtualkey.OrderOption{nullsLast, entvirtualkey.ByExpiresAt(dir)}
	}
	return []entvirtualkey.OrderOption{entvirtualkey.ByID(dir)}
}

func toKey(row *ent.VirtualKey) apikey.Key {
	k := apikey.Key{
		Token:            row.ID,
		KeyName:          row.KeyName,
		UserID:           row.UserID,
		TeamID:           row.TeamID,
		Metadata:         row.Metadata,
		ObjectPermission: apikey.ObjectPermission{VectorStores: row.VectorStores, Files: row.Files},
		ExpiresAt:        utc(row.ExpiresAt),
		Blocked:          row.Blocked,
		CreatedAt:        row.CreatedAt.UTC(),
		UpdatedAt:        row.UpdatedAt.UTC(),
		CreatedBy:        row.CreatedBy,
		UpdatedBy:        row.UpdatedBy,
	}
	if row.KeyAlias != nil {
		k.KeyAlias = *row.KeyAlias
	}
	return k
}

func storeError(err error) error {
	switch {
	case err == nil:
		return nil
	case ent.IsNotFound(err):
		return apikey.ErrNotFound
	case ent.IsConstraintError(err):
		return apikey.ErrAliasTaken
	}
	return err
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
