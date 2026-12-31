package slowkey_test

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"testing"

	"golang.org/x/crypto/scrypt"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/slowkey"
)

func derived(t *testing.T, secret, purpose, info string) []byte {
	t.Helper()
	root, err := slowkey.New(secret, purpose)
	if err != nil {
		t.Fatal(err)
	}
	key, err := root.Derive(nil, info, 32)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// The parameters are part of the formats the docs describe: others would read nothing of what is stored.
func TestKey(t *testing.T) {
	t.Parallel()
	root, err := scrypt.Key([]byte("sk-1"), []byte("purpose"), 32768, 8, 3, 32)
	if err != nil {
		t.Fatal(err)
	}
	want, err := hkdf.Key(sha256.New, root, nil, "info", 32)
	if err != nil {
		t.Fatal(err)
	}
	key := derived(t, "sk-1", "purpose", "info")
	if !bytes.Equal(key, want) || !bytes.Equal(derived(t, "sk-1", "purpose", "info"), want) {
		t.Errorf("%x, want %x", key, want)
	}
	for _, other := range [][]byte{derived(t, "sk-2", "purpose", "info"), derived(t, "sk-1", "another", "info"), derived(t, "sk-1", "purpose", "id")} {
		if bytes.Equal(key, other) {
			t.Error("another secret, purpose or use has the same key")
		}
	}
}

func TestKeyNeedsASecret(t *testing.T) {
	t.Parallel()
	if _, err := slowkey.New("", "purpose"); err == nil {
		t.Error("a key of no secret")
	}
}
