package responseid_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

const (
	masterKey = "sk-master-probe-00000000"
	saltKey   = "sk-salt-probe-1111"
	aliceHash = "6a691c8e9d3a531ae93d5cca2d32ac3f62574b5b080983879801e58b46516ac2"
)

// The ids a LiteLLM proxy gave alice for resp_up_1 of its deployment gpt-id, by what it encrypted them
// with.
const (
	byMaster = "resp_xLrsQxRsn8vzXiEuhYvjhQ9KPErbXoFMMjOup1r0IjpY8ata-uTHkGa2LIuhmoD9FdNAwVMag6DwykWreudXYizuLqbm2KLbtTNZW53vSnwelsLOtJ2PEFwfcd7b2hHJHiMVFum6qL1Ak4DfFffYh4Yb8cyfJ6opUyUAHshm82awl-PbExKwlozRa3wQv2yM722YcZ8BMBorh3Dgnd5CwhVI1MK7P4m9R5peMVBj1NZOhs7-ewOhWcu1fHPSEViwrgayd6nq6GIQak7003gEGSg-Gdi6hvpvdto5iWjsMYhmaALf8GY5-PWfqTSOLy57752Z8BSBvAtFvsXq-QShQwHca-U3a5NE4b9o"
	bySalt   = "resp_drVBPYMjBYW0K416-AR4fakcF4vSI0Gowc4N0VDqXXRSwNYvVDfIUMZDIXOirerQNM2X_OnpmkuGuahvYpnBeh6us5K1D1DLmNc2EngV0TLYuZ7cnErr5kTLYYhwGOVOsF6IjepclaEhzWgK_x7tmNsSFf1BLbcRUSm5tQSIcNRuhcxPP8SOyGbjXp_QaPhimQpniKsOaPFnSyDQeSTZdDkx-LVSmENuUehXabQ6L6FpG4vTkTjmENck2UOZqahZ4EQL3QEx4jR5Ip14NQQEKt2c7F5KdScttPPSJPEFVP-B6uZcqSWK6YiK_yj8ODMq1GNZLmDJ1luWtx-wOPuPMR_NaIi1iVD3zCTi"
	byGCM    = "resp_v2:gcm:w6OwOY3v03oXz840jFCb7yoTg1X5NSx9OsKmDeV3B6wz2_zGxW5YqHuJAshsc6-Th2mBoFc1tmoGO33gek1xDYZ-nIAVySQPqMlnQvV6_XeMmXq19r5-yYqVhETl_VcOo8Mw0W57CXCrvx4JmT-ybVFW7VkUaqDG89XlfjWMg2ryFUEvDTPJbfN0Hbfh4uQ3mIWBwgcKtfwF5WSY--x2qrE3X2HAtxDntw1Ss5yXN-5Vg3yAL2CFWM-qH7A0eoP5LZhIF5JcFSCt7yHMQ6Kc611beTRbK903bnOg6PLhJd2ERAAMRP7vE7gFPKW1KvGhPfk1fnqGMkqUg0Afzn8P"
	// holdsPrefix is one of alice's with a "resp_" in what it is encrypted to, which LiteLLM itself refuses her
	holdsPrefix = "resp_uhRsFh-dwbaSdCTGUk1hyITg52BS8q6g5gSWMLsxf9go7-5PUlLSx90WX6pItlBfsxBGq2VfPor3OYvtgRNP7wMwVWS0PLrLlqSJ2aJAWB_7W5I9MqZ5lnaF1gKdJG3lywzMczDwhkfVjncTH7Rb5xJXIuyV7cevpqDE1vmV-d5ebJwr7ghFWGYKigxL8_kdhqhC5MSglUuYprtC9tvmifax5xLNMKRdNN4Ksx41Go4dk1BeTAQzo1pzwQ45oIt0xGRFjTNxZpwKAmZZJ83CX9V8MlhHnzicxBKK3resp_McGQLF85-FtRvS0aRKdiYmfxnRDC5qKWDpikbtVfiQMlxB0ccE9OIzYOeF"
	// ofSemicolon and ofName are those of the users "dept;alice" and "x user_id:bob"
	ofSemicolon = "resp_E3n87hWouwpGyBQeV5yqKxTzRKteJMykB9DKbS0TbjQeND6kM-T25NWohFu833ZXf9InzRflul6HqxhG0wKsm2eStoJZtNOxGClieOiVeSJ4bZ0R3ituWqLb23PSglI3UbOeowolAQCtBfh6lTMsz1TH8Lr80geVEyOb0OaqtPCWuY2eV9G_DuUy3Cicz7p73eWhNF4RSwVLJgmUqmcRoinJQzy6d3D7VFS8q1USWUrVqx_jZiU5oQvAtOjQUHNEj6V0HP1D6uMaTZOktK2rCh8="
	ofName      = "resp_C7MXtDk3Ye0W5yx_X-KNiVUEzZL4nbP3ne0wzj5hcgi7OOutoBJtHL5iV99EoZ4fKZ1LgFKIQXwcp7bpR-fiq_pzsQlX_tJ6SmMTZGfaCKRqTHSB7bzj8TZKBC2FuECl7uiRdZ2yran-7AGWqjsSLQUPGxBn382LIQkZtSqHbSzQp1Wi8SP2w76ESS0xuq4nM9ia2Sd01bk-LLVgYLs_RJjAwVTnQQLFnoRkv9wJTV0kPgvawrGKsuiwPOXUaa4-LiukP4HrqWdDeg_O47Wp0U41Spk="
	// and those of users and teams whose id looks escaped, and of the user "key:b0b"
	ofEscapedUser      = "resp_mAg_laLN5N4zBiAGHB3gtQdfJVqFY43gl3D9BK6e4wNknrayX1DuQDFcDCLRh-0umdPeMrA-JV7pkav7CJalcbrMA6RXFvpQlQnF51uSDkaFk3DS1AtL3NNZIdSZmNGkRDg2fpXa40BggudT3xfjquRWFacOJqRerWWPqIiX3SJRj1_cHkpDywhUHGElmX5uXY3f2ZKW0ASiEG1TgOU7o-VYWRhFanjkE1UUMLzERew_yYmWG3mlCpHr5dSMLBY76OtOHiAkHqnFua39ScxOztkP_n4="
	ofEscapedTeam      = "resp_afuY2pc_-5YmxtDXjRaxRYE2qLG4tc7f4QcAe1Q2BSRHm9rSD0MGK1K301TjJakrEQ-JdlYUtmUGate8GKuQyGPcTSZnxfFSE0ZAm3AivcWncPZnz3KFccDwje9jo1GguCRVyCqrrs_XWXrndhYc_xYUyVYLMOixTx-mzFnvi8j1nwv6sSvUwc8bm4wph6064FyPubQPqEm-aOyoc63kVhz82AVzTT3zuMIUw4OAriVN_WjfpDQw4zuQ3nv-4LdK0g7gc0U5u_HHM4mDMUCwwhrOjXs="
	ofEscapedSemicolon = "resp_B-yEpbAorKnXwudJ4HRq8N744_aoGEg-aONa8rrPSGj2PqkRTiv3eEHrs40KHL6rwbK4h4m5Wn6j8R1tPryPVWtaTsbRjOOQka9KgFvRWzSeQECxYcjLKioW2E4iaI0j9enXruHYjNTutMDVLcB66R0gmDMAYfmMxLvCyLOvDvp5tdjWo4AO_-fW4MNKLTIvEMXmPsfgf3B7wgo7YHCKWxF_6Sirsu6yV5lVuYbK-naFX2wr_oYvwsmNqPMdufV5wJiHYu72UUhsmppz8oolSH3NzgJguTbpXw=="
	ofEscapedWestTeam  = "resp_84ZlNNhfAnRhVlgz9vlCSaOCJm9edqATwmCTnjxJIxuhSJy8MGH7XOJfpB3fazaaKylS88riMJm8_ReegDtqi7KzYlCkYKBMnrkJ9IG-V7SKUrTdeJIlsGs2skBLtBdCYadqxL17pA1WNJ1gbvWfEydJ1oEZsO6tssFWtESdkykg7VlPQfUyeNVS__jt5rMohm00jW0QbLpwb6Ur0Goy3csGhW_YliYQO0nGVFpTSWGFGh3VMDQxw1j4umVICLZrlELTHdx5qH9B9O9tFRROo_oefc9qUvi4KA=="
	ofKeyName          = "resp_2SvHts7y6SZf39_29x_E_p-cHRdY_wsOF3vUBm9-EVxU-gdOFB4oy5_UlOKe4aGm6Yr_nTwCiT4CgvUuj3752FZtW6uNHELBp-kiAlJaORx1HZ4CcPYix8RQqNt3A5DRr_anDKt1rQ3zRIxzerZeaL8FCyiYxh1YgyiVUzO-B_3pFImglq55xkTbC_IcnWxuAUOYEhnFHumArD_WH9ogAvmqIjZHbuXXEphRe6E9tbSUqtiMYjxuHVcAvAEk5zqc5DmGLSV__V9qoi5vLxY="
)

var (
	routed = llm.EncodeResponseID("openai", "gpt-id", "resp_up_1")
	alice  = hook.UserAPIKeyAuth{APIKeyHash: aliceHash}
	bob    = hook.UserAPIKeyAuth{APIKeyHash: "b0b"}
	admin  = hook.UserAPIKeyAuth{APIKeyHash: "adm1n", UserID: "default_user_id", UserRole: hook.RoleProxyAdmin}
)

func user(id, team string) hook.UserAPIKeyAuth {
	return hook.UserAPIKeyAuth{APIKeyHash: "h-" + id + "-" + team, UserID: id, TeamID: team}
}

func security(s responseid.Settings) *responseid.Security {
	if s.SigningKeys == nil {
		s.SigningKeys = []string{masterKey}
	}
	return responseid.New(s)
}

// seal is the id auth gets for the response of routed.
func seal(s *responseid.Security, auth hook.UserAPIKeyAuth) string {
	id, _ := s.Advertise(routed, responseid.Addressed{}, auth)
	return id
}

const (
	unmanaged = "was not issued by this proxy"
	unowned   = "Forbidden. This response id has no associated owner"
	otherUser = "not associated with the user"
	otherTeam = "not associated with the team"
)

// refused checks err is a 403 that says want, "" for no error.
func refused(t *testing.T, err error, want string) {
	t.Helper()
	he, ok := errors.AsType[*hook.HTTPError](err)
	switch {
	case want == "" && err != nil:
		t.Errorf("refused: %v", err)
	case want == "":
	case !ok || he.StatusCode != 403 || he.Class != "HTTPException" || he.Refused != hook.RefusedByHook:
		t.Errorf("err = %#v, want the hook's 403", err)
	default:
		if detail, _ := he.Detail.(string); !strings.Contains(detail, want) {
			t.Errorf("detail %q, want %q", detail, want)
		}
	}
}

func TestLiteLLMIDsAreRead(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ key, id string }{
		"master key": {masterKey, byMaster}, "salt key": {saltKey, bySalt}, "AES-GCM": {masterKey, byGCM},
		"with a prefix in it": {masterKey, holdsPrefix},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// whichever algorithm new ids are encrypted with
			for _, gcm := range []bool{false, true} {
				s := security(responseid.Settings{SigningKeys: []string{tt.key}, AESGCM: gcm})
				got, err := s.Authorize(tt.id, alice)
				if err != nil || got.ID != routed || got.Held != tt.id {
					t.Errorf("Authorize = %+v, %v", got, err)
				}
				_, err = s.Authorize(tt.id, bob)
				refused(t, err, otherUser)
			}
			_, err := security(responseid.Settings{SigningKeys: []string{"another key"}}).Authorize(tt.id, alice)
			refused(t, err, unmanaged)
		})
	}
}

func TestAdvertise(t *testing.T) {
	t.Parallel()
	for _, gcm := range []bool{false, true} {
		s := security(responseid.Settings{AESGCM: gcm})
		a, b := seal(s, alice), seal(s, alice)
		if a == b || !strings.HasPrefix(a, "resp_") || strings.HasPrefix(a, "resp_v2:gcm:") != gcm {
			t.Errorf("ids %q, %q", a, b)
		}
		held, err := s.Authorize(a, alice)
		if err != nil || held.ID != routed {
			t.Fatalf("own id: %+v, %v", held, err)
		}
		// the response addressed keeps the id its client holds, and is logged with a new one
		if sent, logged := s.Advertise(routed, held, alice); sent != a || logged == a || logged == routed {
			t.Errorf("addressed: sent %q logged %q", sent, logged)
		}
		// another response (the one that continues it) gets its own
		if sent, logged := s.Advertise(llm.EncodeResponseID("openai", "gpt-id", "resp_up_2"), held, alice); sent == a || sent != logged {
			t.Errorf("continuation: sent %q logged %q", sent, logged)
		}
	}
	s := security(responseid.Settings{})
	held, err := s.Authorize(seal(s, alice), alice)
	if err != nil {
		t.Fatal(err)
	}
	// LiteLLM compares the provider's ids alone
	if sent, _ := s.Advertise(llm.EncodeResponseID("openai", "another", "resp_up_1"), held, alice); sent != held.Held {
		t.Errorf("the same id of another deployment: %q", sent)
	}
	for name, s := range map[string]*responseid.Security{
		"disabled": security(responseid.Settings{Disabled: true}), "no key": responseid.New(responseid.Settings{}), "none": nil,
		"empty keys": responseid.New(responseid.Settings{SigningKeys: []string{"", ""}}),
	} {
		if got := seal(s, alice); got != routed {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestOwners(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	for _, tt := range []struct {
		name         string
		maker, asker hook.UserAPIKeyAuth
		want         string
	}{
		{"own key", alice, alice, ""},
		{"other key", alice, bob, otherUser},
		{"admin", alice, admin, ""},
		{"key for an admin's", admin, alice, otherUser},
		{"another key of the user", user("u1", ""), hook.UserAPIKeyAuth{APIKeyHash: "x", UserID: "u1"}, ""},
		{"the user's key in a team", user("u1", ""), user("u1", "red"), ""},
		{"another user", user("u1", ""), user("u2", ""), otherUser},
		{"another user of the team", user("u1", "red"), user("u2", "red"), otherUser},
		{"the user in another team", user("u1", "red"), user("u1", "blue"), otherTeam},
		{"the user outside the team", user("u1", "red"), user("u1", ""), otherTeam},
		{"a user of the team", user("", "red"), user("u1", "red"), ""},
		{"another team", user("", "red"), user("", "blue"), otherTeam},
		{"a key without a team", user("", "red"), alice, otherTeam},
		{"nobody's", hook.UserAPIKeyAuth{}, alice, unowned},
		{"nobody's, for nobody", hook.UserAPIKeyAuth{}, hook.UserAPIKeyAuth{}, unowned},
		{"nobody's, for an admin", hook.UserAPIKeyAuth{}, admin, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			id := seal(s, tt.maker)
			got, err := s.Authorize(id, tt.asker)
			refused(t, err, tt.want)
			if tt.want == "" && got.ID != routed || tt.want != "" && got != (responseid.Addressed{}) {
				t.Errorf("addressed %+v", got)
			}
			if _, err := security(responseid.Settings{Disabled: true}).Authorize(id, tt.asker); err != nil {
				t.Errorf("disabled: %v", err)
			}
			_, err = security(responseid.Settings{AllowUnmanaged: true}).Authorize(id, tt.asker)
			refused(t, err, tt.want)
		})
	}
}

// The id for a response that goes on from what is not known to be its maker's says so, and LiteLLM reads it as any other.
func TestUnprovenResponses(t *testing.T) {
	t.Parallel()
	for _, gcm := range []bool{false, true} {
		s := security(responseid.Settings{AllowUnmanaged: true, AESGCM: gcm})
		for _, maker := range []hook.UserAPIKeyAuth{alice, user("u1", "red"), user("u;1", "red")} {
			for _, unproven := range []bool{false, true} {
				id, _ := s.Advertise(routed, responseid.Addressed{Unproven: unproven}, maker)
				got, err := s.Authorize(id, maker)
				if err != nil || got.ID != routed || got.Unproven != unproven || s.Proven(got, maker) == unproven || s.Proven(got, admin) {
					t.Errorf("%+v, %v, want unproven: %v", got, err, unproven)
				}
				if text, ok := openAsLiteLLM(t, id); ok && !strings.Contains(maker.UserID, ";") {
					first, _, _ := strings.Cut(text, ";")
					if _, read, _ := strings.CutLast(first, "response_id:"); !strings.HasPrefix(text, "litellm_proxy") || read != routed {
						t.Errorf("LiteLLM reads %q", text)
					}
				}
			}
		}
		if got, err := s.Authorize(routed, alice); err != nil || !got.Unproven || s.Proven(got, alice) {
			t.Errorf("an id that is not encrypted: %+v, %v", got, err)
		}
	}
	strict := security(responseid.Settings{})
	if got, err := strict.Authorize(seal(strict, user("", "red")), user("u1", "red")); err != nil || !strict.Proven(got, user("u1", "red")) {
		t.Errorf("a team-mate's: %+v, %v", got, err)
	}
}

// What the id of a response says of its maker names it as its own calls' records do.
func TestMaker(t *testing.T) {
	t.Parallel()
	for _, maker := range []hook.UserAPIKeyAuth{alice, user("u1", ""), user("u1", "red"), user("", "red"), user("u;1", "red;west"), user("key:"+aliceHash, "")} {
		store := &memItems{}
		s := security(responseid.Settings{Items: store})
		got, err := s.Authorize(seal(s, maker), admin)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RecordItems(t.Context(), []string{"msg_1"}, nil, got.Maker.Auth()); err != nil {
			t.Fatal(err)
		}
		refused(t, authorizeItems(t, s, refs("msg_1"), maker), "")
		if err := authorizeItems(t, s, refs("msg_1"), user("u2", "blue")); err == nil {
			t.Errorf("%+v's is another's", maker)
		}
	}
	s := security(responseid.Settings{AllowUnmanaged: true})
	for _, id := range []string{seal(s, hook.UserAPIKeyAuth{}), routed} {
		if got, err := s.Authorize(id, admin); err != nil || got.Maker != (responseid.Maker{}) {
			t.Errorf("%q is %+v's, %v", id, got.Maker, err)
		}
	}
}

// A user or team id is its own whatever is in it, and no other's.
func TestDelimitersInOwners(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	ids := []string{
		"dept", "alice", "dept;alice", "dept;bob", "dept%3Balice", "escaped:dept%3Balice", "escaped:dept;alice", "escaped:", ";", "; ",
		"bob", "x user_id:bob", "user_id:bob", "x team_id:bob", "team_id:bob", "bob;team_id:", ";team_id:bob", "bob;team_id:alice", ";user_id:bob;team_id:alice",
		"response_id:x", "a b", "a+b", "%", "é", "key:", "key:b0b",
	}
	for _, maker := range ids {
		for _, asker := range ids {
			for field, as := range map[string]func(string) hook.UserAPIKeyAuth{
				"user":           func(id string) hook.UserAPIKeyAuth { return user(id, "") },
				"team":           func(id string) hook.UserAPIKeyAuth { return user("", id) },
				"user of a team": func(id string) hook.UserAPIKeyAuth { return user(id, "red") },
				"team of a user": func(id string) hook.UserAPIKeyAuth { return user("u1", id) },
			} {
				got, err := s.Authorize(seal(s, as(maker)), as(asker))
				if allowed := err == nil; allowed != (maker == asker) || allowed && got.ID != routed {
					t.Errorf("%s %q asks for what %q made: %+v, %v", field, asker, maker, got, err)
				}
			}
			// nor is a user a team, or the parts of either both
			if _, err := s.Authorize(seal(s, user(maker, "")), user("", asker)); err == nil {
				t.Errorf("team %q reads what user %q made", asker, maker)
			}
		}
	}
	// a user named as the owner of a key's response is not that key
	named := user("key:b0b", "")
	if _, err := s.Authorize(seal(s, bob), named); err == nil {
		t.Error("the user key:b0b reads what the key b0b made")
	}
	if _, err := s.Authorize(seal(s, named), bob); err == nil {
		t.Error("the key b0b reads what the user key:b0b made")
	}
	for _, both := range []hook.UserAPIKeyAuth{user("dept", "alice"), user("a", "blue;team_id:red"), user("a;team_id:blue", "red")} {
		for _, asker := range []hook.UserAPIKeyAuth{user("dept;alice", ""), user("dept", "alice"), user("a", "blue;team_id:red"), user("a;team_id:blue", "red"), user("a", "blue"), user("a", "red")} {
			if _, err := s.Authorize(seal(s, both), asker); (err == nil) != (both.UserID == asker.UserID && both.TeamID == asker.TeamID) {
				t.Errorf("%+v asks for what %+v made: %v", asker, both, err)
			}
		}
	}
}

// What LiteLLM writes for them is read as whose it is when that is clear, and as nobody's otherwise.
func TestLiteLLMDelimiters(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	for _, tt := range []struct {
		id    string
		asker hook.UserAPIKeyAuth
		want  string
	}{
		{ofName, user("x user_id:bob", ""), ""},
		{ofName, user("bob", ""), otherUser},
		{ofSemicolon, user("dept", "alice"), unowned},
		{ofSemicolon, user("dept", ""), unowned},
		{ofSemicolon, user("dept;alice", ""), unowned},
		{ofSemicolon, admin, ""},
		{ofEscapedUser, user("escaped:alice", ""), ""},
		{ofEscapedUser, user("alice", ""), otherUser},
		{ofEscapedTeam, user("", "escaped:alice"), ""},
		{ofEscapedTeam, user("", "alice"), otherTeam},
		{ofEscapedSemicolon, user("escaped:red%3Bwest", ""), ""},
		{ofEscapedSemicolon, user("red;west", ""), otherUser},
		{ofEscapedWestTeam, user("u1", "escaped:red%3Bwest"), ""},
		{ofEscapedWestTeam, user("", "red;west"), otherTeam},
		// a user is not the key its id names
		{ofKeyName, user("key:b0b", ""), otherUser},
	} {
		got, err := s.Authorize(tt.id, tt.asker)
		refused(t, err, tt.want)
		if tt.want == "" && got.ID != routed {
			t.Errorf("addressed %+v", got)
		}
	}
}

// An id LiteLLM would read as another's is encrypted so that only meteor-llm reads it, by any of the signing
// keys: with a key LiteLLM does not derive, which tells an escaped value from one that looks it.
func TestOwnKey(t *testing.T) {
	t.Parallel()
	west := user("", "red;west")
	for _, gcm := range []bool{false, true} {
		sealed := seal(security(responseid.Settings{AESGCM: gcm}), west)
		if text, ok := openAsLiteLLM(t, sealed); ok {
			t.Errorf("LiteLLM reads %q", text)
		}
		if text, ok := openAsLiteLLM(t, seal(security(responseid.Settings{AESGCM: gcm}), user("escaped:alice", "red"))); !ok || !strings.HasSuffix(text, ";user_id:escaped:alice;team_id:red") {
			t.Errorf("LiteLLM reads %q of an ordinary owner", text)
		}
		rotated := security(responseid.Settings{SigningKeys: []string{"new", masterKey}, AESGCM: gcm})
		for name, id := range map[string]string{"the old key": sealed, "the new key": seal(rotated, west)} {
			if got, err := rotated.Authorize(id, west); err != nil || got.ID != routed {
				t.Errorf("by %s: %+v, %v", name, got, err)
			}
			_, err := rotated.Authorize(id, user("", "red"))
			refused(t, err, otherTeam)
			_, err = rotated.Authorize(id, user("", "escaped:red%3Bwest"))
			refused(t, err, otherTeam)
		}
		_, err := security(responseid.Settings{SigningKeys: []string{"another key"}}).Authorize(sealed, west)
		refused(t, err, unmanaged)
	}
}

// openAsLiteLLM decrypts an id with the master key as LiteLLM does.
func openAsLiteLLM(t *testing.T, id string) (string, bool) {
	t.Helper()
	encoded, isGCM := strings.CutPrefix(strings.TrimPrefix(id, "resp_"), "v2:gcm:")
	raw, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte(masterKey))
	if !isGCM {
		plain, ok := secretbox.Open(nil, raw[24:], (*[24]byte)(raw), &key)
		return string(plain), ok
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], nil)
	return string(plain), err == nil
}

func TestEmptySigningKeys(t *testing.T) {
	t.Parallel()
	mixed := security(responseid.Settings{SigningKeys: []string{"", masterKey, ""}})
	if got, err := mixed.Authorize(byMaster, alice); err != nil || got.ID != routed {
		t.Errorf("by the key that is set: %+v, %v", got, err)
	}
	if got, err := security(responseid.Settings{}).Authorize(seal(mixed, alice), alice); err != nil || got.ID != routed {
		t.Errorf("encrypted with an empty key: %+v, %v", got, err)
	}
	// anyone can encrypt an id with SHA-256("")
	key := sha256.Sum256(nil)
	nonce := [24]byte{1}
	forged := "resp_" + base64.URLEncoding.EncodeToString(secretbox.Seal(nonce[:], []byte("litellm_proxy:responses_api:response_id:"+routed+";user_id:key:b0b;team_id:"), &nonce, &key))
	_, err := mixed.Authorize(forged, bob)
	refused(t, err, unmanaged)
	if got, err := responseid.New(responseid.Settings{SigningKeys: []string{""}}).Authorize(forged, bob); err != nil || got.ID != forged || got.Held != "" {
		t.Errorf("without a key: %+v, %v", got, err)
	}
}

func TestUnmanagedIDs(t *testing.T) {
	t.Parallel()
	sealed := seal(security(responseid.Settings{}), alice)
	raw, err := base64.URLEncoding.DecodeString(strings.TrimPrefix(sealed, "resp_"))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	for name, id := range map[string]string{
		"the provider's": "resp_up_1",
		"the router's":   routed,
		"tampered":       "resp_" + base64.URLEncoding.EncodeToString(raw),
		"cut":            sealed[:len(sealed)-8],
		"short":          "resp_AAAA",
		"short AES-GCM":  "resp_v2:gcm:AAAA",
		"no prefix":      strings.TrimPrefix(sealed, "resp_"),
		"not ASCII":      "resp_é",
		// LiteLLM reads this as the text of an encrypted id and lets bob at the response
		"forged":            "resp_litellm_proxy:responses_api:response_id:" + strings.TrimPrefix(routed, "resp_") + ";user_id:key:b0b;team_id:",
		"forged, encodable": "resp_" + base64.URLEncoding.EncodeToString([]byte("litellm_proxy:responses_api:response_id:"+routed+";user_id:key:b0b;team_id:")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := security(responseid.Settings{}).Authorize(id, bob)
			refused(t, err, unmanaged)
			for who, tt := range map[string]struct {
				s    *responseid.Security
				auth hook.UserAPIKeyAuth
			}{
				"admin":    {security(responseid.Settings{}), admin},
				"allowed":  {security(responseid.Settings{AllowUnmanaged: true}), bob},
				"disabled": {security(responseid.Settings{Disabled: true}), bob},
				"no key":   {responseid.New(responseid.Settings{}), bob},
			} {
				if got, err := tt.s.Authorize(id, tt.auth); err != nil || got.ID != id || got.Held != "" {
					t.Errorf("%s: %+v, %v", who, got, err)
				}
			}
		})
	}
}

// An id is read as Python's base64 reads it, whatever stands around it, and by any of the keys.
func TestReading(t *testing.T) {
	t.Parallel()
	sealed := seal(security(responseid.Settings{}), alice)
	for _, id := range []string{"junk" + sealed, sealed + "resp_x", sealed + "=", "resp_ \n" + strings.TrimPrefix(sealed, "resp_"), strings.NewReplacer("-", "+", "_", "/", "resp_", "resp_").Replace(sealed)} {
		if got, err := security(responseid.Settings{}).Authorize(id, alice); err != nil || got.ID != routed || got.Held != id {
			t.Errorf("%q: %+v, %v", id, got, err)
		}
	}
	rotated := security(responseid.Settings{SigningKeys: []string{"new", masterKey}})
	if _, err := rotated.Authorize(sealed, alice); err != nil {
		t.Errorf("by the second key: %v", err)
	}
	_, err := security(responseid.Settings{}).Authorize(seal(rotated, alice), alice)
	refused(t, err, unmanaged)
}

func TestAuthorizeComparison(t *testing.T) {
	t.Parallel()
	s := security(responseid.Settings{})
	own, others := seal(s, bob), seal(s, alice)
	options := func(id any) map[string]any {
		return map[string]any{"ttl": "1h", "comparison_response_id": id}
	}
	at := func(m map[string]any) any {
		o, _ := m["prompt_cache_options"].(map[string]any)
		return o["comparison_response_id"]
	}
	top := map[string]any{"prompt_cache_options": options(own)}
	refused(t, s.AuthorizeComparison(top, bob), "")
	if at(top) != routed {
		t.Errorf("top %v", top)
	}
	extra := map[string]any{"prompt_cache_options": options(others), "extra_body": map[string]any{"prompt_cache_options": options(own)}}
	refused(t, s.AuthorizeComparison(extra, bob), "")
	if at(extra["extra_body"].(map[string]any)) != routed {
		t.Errorf("extra_body %v", extra)
	}
	refused(t, s.AuthorizeComparison(map[string]any{"prompt_cache_options": options(others)}, bob), otherUser)
	refused(t, s.AuthorizeComparison(map[string]any{"prompt_cache_options": options("")}, bob), unmanaged)
	refused(t, s.AuthorizeComparison(map[string]any{"extra_body": map[string]any{"prompt_cache_options": options(others)}}, bob), otherUser)
	for _, body := range []map[string]any{{}, {"prompt_cache_options": nil}, {"prompt_cache_options": options(nil)},
		{"prompt_cache_options": options(1)}, {"prompt_cache_options": options(others), "extra_body": map[string]any{"prompt_cache_options": nil}}} {
		refused(t, s.AuthorizeComparison(body, bob), "")
	}
}
