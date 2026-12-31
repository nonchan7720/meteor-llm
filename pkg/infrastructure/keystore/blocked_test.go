package keystore_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/scrypt"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/slowkey"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// decrypt opens the row id of blocked_texts with nothing but the database and the secret, as
// docs/guardrails.md says; sealed replaces its sealed text when it is not empty.
func decrypt(t *testing.T, db *sql.DB, secret, id, sealed string) ([]byte, error) {
	t.Helper()
	var at time.Time
	var expires sql.NullTime
	f := make([]string, 13)
	// the ids are the test's own
	if err := db.QueryRowContext(t.Context(), `SELECT id, call_id, created_at, key_hash, key_alias, user_id, team_id, guardrail_name, guardrail_mode,
		direction, call_type, model, expires_at, sealed_text FROM blocked_texts WHERE id = '`+id+`'`).Scan(
		&f[0], &f[1], &at, &f[2], &f[3], &f[4], &f[5], &f[6], &f[7], &f[8], &f[9], &f[10], &expires, &f[12]); err != nil {
		t.Fatal(err)
	}
	if sealed == "" {
		sealed = f[12]
	}
	if expires.Valid {
		f[11] = fmt.Sprint(expires.Time.UnixMicro())
	}
	parts := strings.Split(sealed, ".")
	salt, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	root, err := scrypt.Key([]byte(secret), salt, 32768, 8, 3, 32)
	if err != nil {
		t.Fatal(err)
	}
	key, err := hkdf.Key(sha256.New, root, nil, "meteor-llm/blocked-texts/v1/aes-256-gcm", 32)
	if err != nil {
		t.Fatal(err)
	}
	var bound strings.Builder
	for _, v := range append([]string{parts[0], parts[1], f[0], f[1], fmt.Sprint(at.UnixMicro())}, f[2:12]...) {
		fmt.Fprintf(&bound, "%d:%s,", len(v), v)
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return gcm.Open(nil, b[:12], b[12:], []byte(bound.String()))
}

// A refused call is stored with its text encrypted: the database holds none of it in the clear, whoever has
// the key reads it, and a row that was changed, or holds another's text, does not open.
func TestBlockedTexts(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, dsn, err := keystore.DSN(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(driver, func(t *testing.T) {
			s := openStore(t, url)
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			sealer, err := blockedtext.NewSealer(func(salt []byte) (blockedtext.Keys, error) { return slowkey.New("sk-secret", string(salt)) })
			if err != nil {
				t.Fatal(err)
			}
			// an alias of the longest there is, and a text longer than MySQL's text
			call := blockedtext.Call{ID: ids.UUID(), At: time.Now(), KeyHash: "h", KeyAlias: strings.Repeat("あ", 300), UserID: "u ", TeamID: "",
				GuardrailName: "g", Mode: "post_call", Direction: blockedtext.Output, CallType: "aresponses", Model: "gpt"}
			long := strings.Repeat("MARKER-7f3a ", 10000)
			var rows [2]string
			for i, text := range []string{long, "another"} {
				if rows[i] = ids.UUID(); i == 0 {
					call.ExpiresAt = call.At.AddDate(0, 1, 0)
				} else {
					call.ExpiresAt = time.Time{}
				}
				row, err := sealer.Seal(rows[i], call, blockedtext.Texts{Refused: []string{text}, Request: []any{map[string]any{"role": "user", "content": "q"}}})
				if err != nil {
					t.Fatal(err)
				}
				if err := s.AddBlockedText(t.Context(), row); err != nil {
					t.Fatal(err)
				}
			}
			plain, err := decrypt(t, db, "sk-secret", rows[0], "")
			if err != nil {
				t.Fatal(err)
			}
			var texts blockedtext.Texts
			if err := json.Unmarshal(plain, &texts); err != nil || texts.Refused[0] != long || texts.Request == nil {
				t.Errorf("%d texts of %d bytes, %v", len(texts.Refused), len(plain), err)
			}
			if _, err := decrypt(t, db, "sk-secret", rows[1], ""); err != nil {
				t.Errorf("the row that never expires: %v", err)
			}
			var other string
			if err := db.QueryRowContext(t.Context(), "SELECT sealed_text FROM blocked_texts WHERE id = '"+rows[1]+"'").Scan(&other); err != nil {
				t.Fatal(err)
			}
			if _, err := decrypt(t, db, "sk-secret", rows[0], other); err == nil {
				t.Error("the text of another row opened")
			}
			if _, err := decrypt(t, db, "sk-other", rows[0], ""); err == nil {
				t.Error("opened with another key")
			}
			if _, err := db.ExecContext(t.Context(), "UPDATE blocked_texts SET user_id = 'someone' WHERE id = '"+rows[0]+"'"); err != nil {
				t.Fatal(err)
			}
			if _, err := decrypt(t, db, "sk-secret", rows[0], ""); err == nil {
				t.Error("a row given to another user opened")
			}
		})
	}
}

// The rows go once they expire, the first of them first, and several processes may delete at once.
func TestDeleteBlockedTexts(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) {
			s := openStore(t, url)
			// a server database outlives the test: start with none that expired
			for {
				if n, err := s.DeleteBlockedTexts(t.Context(), time.Now().Add(time.Hour), 1000); err != nil {
					t.Fatal(err)
				} else if n == 0 {
					break
				}
			}
			now := time.Now().UTC().Truncate(time.Second)
			for _, expires := range []time.Time{{}, now.AddDate(10, 0, 0)} {
				// what another process keeps, or never deletes
				call := blockedtext.Call{ID: ids.UUID(), At: now.AddDate(-1, 0, 0), ExpiresAt: expires}
				if err := s.AddBlockedText(t.Context(), blockedtext.Row{ID: ids.UUID(), Call: call, Sealed: "x"}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 50 {
				call := blockedtext.Call{ID: ids.UUID(), At: now, ExpiresAt: now.Add(-time.Duration(i) * time.Second)}
				if err := s.AddBlockedText(t.Context(), blockedtext.Row{ID: ids.UUID(), Call: call, Sealed: "x"}); err != nil {
					t.Fatal(err)
				}
			}
			// 40 are before then: the one of that very time is kept
			before := now.Add(-9 * time.Second)
			if n, err := s.DeleteBlockedTexts(t.Context(), before, 7); n != 7 || err != nil {
				t.Errorf("deleted %d, %v", n, err)
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					for {
						n, err := s.DeleteBlockedTexts(t.Context(), before, 5)
						if err != nil {
							t.Error(err)
						}
						if n == 0 || err != nil {
							return
						}
					}
				})
			}
			wg.Wait()
			if n, err := s.DeleteBlockedTexts(t.Context(), now.Add(time.Second), 100); n != 10 || err != nil {
				t.Errorf("%d were left, %v", n, err)
			}
		})
	}
}
