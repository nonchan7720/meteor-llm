// Package keystore stores the virtual keys in SQLite, MySQL or PostgreSQL with ent. The schema is
// created and migrated when the store opens.
package keystore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib" // the pgx driver of database/sql
	_ "modernc.org/sqlite"             // the sqlite driver of database/sql

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent"
	entapikey "github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore/ent/apikey"
)

// Store is an apikey.Repository in a database.
type Store struct {
	client *ent.Client
}

var _ apikey.Repository = (*Store)(nil)

// Open connects to the database at databaseURL (sqlite://path, file:path, mysql://user:pass@host:port/db
// or postgres[ql]://...) and migrates its schema.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	driver, dsn, err := DSN(databaseURL)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialects[driver], db)))
	if err := client.Schema.Create(ctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("migrate the database: %w", err)
	}
	return &Store{client: client}, nil
}

var dialects = map[string]string{"sqlite": dialect.SQLite, "mysql": dialect.MySQL, "pgx": dialect.Postgres}

// sqlitePragmas are the connection settings of SQLite: ent's migration needs foreign keys, and a
// writer waits for another instead of failing.
var sqlitePragmas = []string{"_pragma=foreign_keys(1)", "_pragma=busy_timeout(5000)"}

// DSN is the database/sql driver and data source name of a database URL.
func DSN(databaseURL string) (driver, dsn string, err error) {
	scheme, rest, _ := strings.Cut(databaseURL, "://")
	switch {
	case strings.HasPrefix(databaseURL, "file:"):
		return "sqlite", withQuery(databaseURL, sqlitePragmas...), nil
	case scheme == "sqlite" || scheme == "sqlite3":
		if rest == "" {
			return "", "", errors.New("database_url: a sqlite URL needs a path (sqlite://path/to/file.db)")
		}
		return "sqlite", withQuery("file:"+rest, sqlitePragmas...), nil
	case scheme == "mysql":
		dsn, err := mysqlDSN(databaseURL)
		return "mysql", dsn, err
	case scheme == "postgres" || scheme == "postgresql":
		u, err := url.Parse(databaseURL)
		if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			return "", "", errors.New("database_url: a PostgreSQL URL needs a host and a database (postgresql://user:pass@host:5432/db)")
		}
		return "pgx", databaseURL, nil
	}
	return "", "", fmt.Errorf("database_url: %q is not a sqlite://, file:, mysql:// or postgresql:// URL", redact(databaseURL))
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
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return "", errors.New("database_url: a MySQL URL needs a host and a database (mysql://user:pass@host:3306/db)")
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

// redact is a URL without its password.
func redact(databaseURL string) string {
	if u, err := url.Parse(databaseURL); err == nil {
		return u.Redacted()
	}
	return "(unparsable URL)"
}

// Close closes the database.
func (s *Store) Close() error {
	return s.client.Close()
}

// Create stores a new key.
func (s *Store) Create(ctx context.Context, k apikey.Key) error {
	now := time.Now().UTC()
	q := s.client.APIKey.Create().
		SetID(k.Token).
		SetKeyName(k.KeyName).
		SetNillableKeyAlias(nonEmpty(k.KeyAlias)).
		SetUserID(k.UserID).
		SetTeamID(k.TeamID).
		SetNillableExpiresAt(utc(k.ExpiresAt)).
		SetBlocked(k.Blocked).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		SetCreatedBy(k.CreatedBy).
		SetUpdatedBy(k.CreatedBy)
	if k.Metadata != nil {
		q.SetMetadata(k.Metadata)
	}
	return storeError(q.Exec(ctx))
}

// Get returns the key with the token.
func (s *Store) Get(ctx context.Context, token string) (apikey.Key, error) {
	row, err := s.client.APIKey.Get(ctx, token)
	if err != nil {
		return apikey.Key{}, storeError(err)
	}
	return toKey(row), nil
}

// Update replaces the stored key of k.Token.
func (s *Store) Update(ctx context.Context, k apikey.Key) error {
	q := s.client.APIKey.UpdateOneID(k.Token).
		SetKeyName(k.KeyName).
		SetUserID(k.UserID).
		SetTeamID(k.TeamID).
		SetBlocked(k.Blocked).
		SetUpdatedAt(time.Now().UTC()).
		SetUpdatedBy(k.UpdatedBy)
	if k.KeyAlias == "" {
		q.ClearKeyAlias()
	} else {
		q.SetKeyAlias(k.KeyAlias)
	}
	if k.ExpiresAt == nil {
		q.ClearExpiresAt()
	} else {
		q.SetExpiresAt(k.ExpiresAt.UTC())
	}
	if k.Metadata == nil {
		q.ClearMetadata()
	} else {
		q.SetMetadata(k.Metadata)
	}
	return storeError(q.Exec(ctx))
}

// Delete removes the keys with the tokens and returns those that were stored.
func (s *Store) Delete(ctx context.Context, tokens []string) ([]string, error) {
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	found, err := tx.APIKey.Query().Where(entapikey.IDIn(tokens...)).IDs(ctx)
	if err == nil && len(found) > 0 {
		_, err = tx.APIKey.Delete().Where(entapikey.IDIn(found...)).Exec(ctx)
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return found, tx.Commit()
}

// List returns the keys the filter selects, newest first, and how many there are in all.
func (s *Store) List(ctx context.Context, f apikey.Filter) ([]apikey.Key, int, error) {
	q := s.client.APIKey.Query()
	if f.UserID != "" {
		q.Where(entapikey.UserID(f.UserID))
	}
	if f.TeamID != "" {
		q.Where(entapikey.TeamID(f.TeamID))
	}
	if f.KeyAlias != "" {
		q.Where(entapikey.KeyAlias(f.KeyAlias))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	q.Order(ent.Desc(entapikey.FieldCreatedAt), ent.Asc(entapikey.FieldID)).Offset(f.Offset)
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

func toKey(row *ent.APIKey) apikey.Key {
	k := apikey.Key{
		Token:     row.ID,
		KeyName:   row.KeyName,
		UserID:    row.UserID,
		TeamID:    row.TeamID,
		Metadata:  row.Metadata,
		ExpiresAt: utc(row.ExpiresAt),
		Blocked:   row.Blocked,
		CreatedAt: row.CreatedAt.UTC(),
		UpdatedAt: row.UpdatedAt.UTC(),
		CreatedBy: row.CreatedBy,
		UpdatedBy: row.UpdatedBy,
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
