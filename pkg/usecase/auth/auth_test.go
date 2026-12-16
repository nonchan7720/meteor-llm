package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

func TestAuthenticate(t *testing.T) {
	a := auth.New([]string{"sk-1", "sk-2"})
	sum := sha256.Sum256([]byte("sk-2"))
	got, err := a.Authenticate("sk-2")
	if err != nil || got.APIKeyHash != hex.EncodeToString(sum[:]) {
		t.Errorf("sk-2: %+v %v", got, err)
	}
	for _, key := range []string{"", "sk-3", "sk-1x"} {
		_, err := a.Authenticate(key)
		if e, ok := errors.AsType[*hook.HTTPError](err); !ok || e.StatusCode != 401 {
			t.Errorf("%q: %v", key, err)
		}
	}
}

func TestNoMasterKeyAllowsAll(t *testing.T) {
	a := auth.New(nil)
	if a.Enabled() {
		t.Error("enabled without keys")
	}
	if _, err := a.Authenticate(""); err != nil {
		t.Error(err)
	}
}
