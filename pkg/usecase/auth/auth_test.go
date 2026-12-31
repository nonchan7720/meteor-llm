package auth_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

func key(k string) auth.Credential {
	return auth.Credential{Key: k, Presented: true}
}

// denial is an error as the client receives it.
type denial struct {
	status              int
	message, typ, param string
}

func asDenial(err error) denial {
	if e, ok := errors.AsType[*hook.ProxyError](err); ok {
		return denial{e.StatusCode, e.Message, e.Type, e.Param}
	}
	return denial{}
}

const noDatabase = "Authentication Error, Invalid proxy server token passed. The key does not match the master key, and no " +
	"database is configured to look up virtual keys. Set DATABASE_URL to use virtual keys."

func TestAuthenticateMasterKey(t *testing.T) {
	t.Parallel()
	a := auth.New([]string{"sk-1", "sk-2"}, nil)
	got, err := a.Authenticate(t.Context(), key("sk-2"))
	if err != nil || got.APIKeyHash != apikey.Hash("sk-2") || got.UserID != auth.ProxyAdminName || got.UserRole != hook.RoleProxyAdmin {
		t.Errorf("sk-2: %+v %v", got, err)
	}
	for c, want := range map[auth.Credential]denial{
		{}:                   {401, "Authentication Error, No api key passed in.", "auth_error", ""},
		{Presented: true}:    {401, "Authentication Error, Malformed API Key passed in. Ensure Key has `Bearer ` prefix.", "auth_error", ""},
		key("sk-3"):          {401, noDatabase, "auth_error", ""},
		key("sk-1x"):         {401, noDatabase, "auth_error", ""},
		key("not-a-virtual"): {401, noDatabase, "auth_error", ""},
	} {
		if _, err := a.Authenticate(t.Context(), c); asDenial(err) != want {
			t.Errorf("%+v: %+v, want %+v", c, asDenial(err), want)
		}
	}
}

// TestNoMasterKey: nobody gets in without a master key, unless everyone is let in on purpose.
func TestNoMasterKey(t *testing.T) {
	t.Parallel()
	closed, open := auth.New(nil, nil), auth.New(nil, nil, auth.AllowAnyone())
	for _, c := range []auth.Credential{{}, {Presented: true}, key("anything"), key("sk-1")} {
		if got, err := closed.Authenticate(t.Context(), c); asDenial(err).status != 401 {
			t.Errorf("%+v: %+v %v, want a 401", c, got, err)
		}
		if got, err := open.Authenticate(t.Context(), c); err != nil || got.UserRole == hook.RoleProxyAdmin {
			t.Errorf("%+v, everyone let in: %+v %v", c, got, err)
		}
	}
	// a master key is asked for all the same
	if _, err := auth.New([]string{"sk-1"}, nil, auth.AllowAnyone()).Authenticate(t.Context(), auth.Credential{}); asDenial(err).status != 401 {
		t.Errorf("with a master key: %v, want a 401", err)
	}
}

func TestAuthenticateVirtualKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 13, 44, 35, 654233789, time.UTC)
	expired := time.Date(2026, 12, 16, 13, 44, 34, 619000000, time.UTC)
	future := now.Add(time.Hour)
	keys := apikeytest.New(
		apikey.Key{Token: apikey.Hash("sk-ok"), KeyAlias: "ci", UserID: "alice", TeamID: "platform", ExpiresAt: &future,
			ObjectPermission: apikey.ObjectPermission{VectorStores: []string{"vs_a"}, Files: []string{"file-a"}}},
		apikey.Key{Token: apikey.Hash("sk-old"), ExpiresAt: &expired},
		apikey.Key{Token: apikey.Hash("sk-blocked"), Blocked: new(true)},
		apikey.Key{Token: apikey.Hash("sk-unblocked"), Blocked: new(false)},
	)
	a := auth.New([]string{"sk-master"}, keys)
	a.Now = func() time.Time { return now }

	got, err := a.Authenticate(t.Context(), key("sk-ok"))
	if err != nil || got.APIKeyHash != apikey.Hash("sk-ok") || got.KeyAlias != "ci" || got.UserID != "alice" || got.TeamID != "platform" || got.UserRole != "" ||
		!slices.Equal(got.VectorStores, []string{"vs_a"}) || !slices.Equal(got.Files, []string{"file-a"}) {
		t.Errorf("sk-ok: %+v %v", got, err)
	}
	for _, c := range []auth.Credential{key("sk-master"), key("sk-unblocked")} {
		if _, err := a.Authenticate(t.Context(), c); err != nil {
			t.Errorf("%s: %v", c.Key, err)
		}
	}
	oldHash := apikey.Hash("sk-old")
	for k, want := range map[string]denial{
		"sk-none": {401, "Authentication Error, Invalid API key provided.", "token_not_found_in_db", "key"},
		// the times as LiteLLM's auth core writes them: to the digits they have
		"sk-old": {401, "Authentication Error - Expired Key. Key Expiry time 2026-12-16T13:44:34.619Z and current time 2026-12-16T13:44:35.654233Z",
			"expired_key", "sk-..." + oldHash[len(oldHash)-4:]},
		"sk-blocked": {401, "Authentication Error, Key is blocked. Update via `/key/unblock` if you're an admin.", "auth_error", ""},
		"not-a-key":  {401, "LiteLLM Virtual Key expected. Received=not-****-key, expected to start with 'sk-'.", "auth_error", ""},
		"short":      {401, "LiteLLM Virtual Key expected. Received=****, expected to start with 'sk-'.", "auth_error", ""},
		"a.b.c": {401, "LiteLLM Virtual Key expected. Received=****, expected to start with 'sk-'. This key has the structure of a JWT, " +
			"but JWT auth is not enabled on this proxy, so it was treated as a virtual key. Set `enable_jwt_auth: true` under " +
			"`general_settings` in your proxy config to authenticate with JWTs.", "auth_error", ""},
	} {
		if _, err := a.Authenticate(t.Context(), key(k)); asDenial(err) != want {
			t.Errorf("%s:\n got  %+v\n want %+v", k, asDenial(err), want)
		}
	}

	// a database that fails is not an invalid key
	keys.Err = errors.New("connection refused")
	if _, err := a.Authenticate(t.Context(), key("sk-ok")); err == nil || asDenial(err).status == 401 {
		t.Errorf("database down: %v", err)
	}
}

func TestExpiryTime(t *testing.T) {
	t.Parallel()
	for in, want := range map[time.Time]string{
		time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC):         "2026-01-02T03:04:05Z",
		time.Date(2026, 1, 2, 3, 4, 5, 250000000, time.UTC): "2026-01-02T03:04:05.250Z",
		time.Date(2026, 1, 2, 3, 4, 5, 250001000, time.UTC): "2026-01-02T03:04:05.250001Z",
		time.Date(2026, 1, 2, 3, 4, 5, 1, time.UTC):         "2026-01-02T03:04:05.000000001Z",
	} {
		if got := auth.ExpiryTime(in); got != want {
			t.Errorf("ExpiryTime(%v) = %s, want %s", in, got, want)
		}
	}
}
