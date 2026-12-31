// Package responseid ties the id of a stored response to the caller it was made for, as LiteLLM's
// ResponsesIDSecurity hook does (proxy/hooks/responses_id_security.py): the id a client gets is
// encrypted with the proxy's signing key together with its owner, and a caller that addresses a
// response (get, delete, cancel, list its input items, continue it, compare with it) has to be that
// owner. Nothing is stored: a LiteLLM with the same signing key reads the ids, and the other way round.
//
// It differs from LiteLLM where that would let a caller past the check. LiteLLM reads an id it cannot
// decrypt as if it were the decrypted text, so a client that writes the text itself
// ("resp_litellm_proxy:...;user_id:<its own>") names any response as its own; here only what decrypts
// names an owner. And an empty LITELLM_SALT_KEY, which LiteLLM encrypts with, is no signing key here
// (see newSealer). And the id for a user or team whose own id would be read as another's is encrypted so that
// LiteLLM does not read it (see needsOwnKey): LiteLLM reads "red;west" as "red", who gets at the responses in its
// place.
//
// Not ported: fips_mode, which derives another key, and the fields a client may send LiteLLM an
// addressed id in (_litellm_addressed_response_id), which LiteLLM checks in place of the request's.
package responseid

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

const (
	idPrefix = "resp_"
	// managedPrefix starts what the id of a response the proxy made decrypts to
	// (SpecialEnums.LITELM_MANAGED_FILE_ID_PREFIX).
	managedPrefix = "litellm_proxy"
	// managedType follows it, and says what the id is of; unprovenType does so for an unproven response (see
	// Addressed). LiteLLM reads neither.
	managedType  = ":responses_api:"
	unprovenType = ":responses_api:unproven:"
	// userField and teamField start the user and team id in it.
	userField = ";user_id:"
	teamField = ";team_id:"
	// keyOwner starts the owner of a response of a key with neither.
	keyOwner = "key:"
)

// Settings are how the ids are protected.
type Settings struct {
	// SigningKeys encrypt the ids: new ones are encrypted with the first, and those encrypted with any
	// of them are read. An empty one is none. Without one no id is encrypted, and those the callers send are
	// taken as they are.
	SigningKeys []string
	// AESGCM encrypts new ids with AES-256-GCM (general_settings.encryption_algorithm) instead of
	// XSalsa20-Poly1305. Ids of either are read.
	AESGCM bool
	// Disabled hands out ids that are not encrypted and lets every caller address every response
	// (general_settings.disable_responses_id_security).
	Disabled bool
	// AllowUnmanaged lets every caller address a response by an id the proxy did not encrypt
	// (general_settings.allow_unmanaged_response_ids).
	AllowUnmanaged bool
	// Items records whom the items of the responses were given to. Without it nobody but the admin may
	// reference one, unless AllowUnmanaged.
	Items ItemStore
	// DenyFiles has a virtual key name only the files its object_permission lists, and those its calls made
	// (general_settings.file_deny_by_default). It holds whether the security is disabled or not.
	DenyFiles bool
}

// Security checks the ids callers send and makes those they get.
type Security struct {
	sealer sealer
	// items records whom the items were given to, nil without a database
	items          ItemStore
	disabled       bool
	allowUnmanaged bool
	denyFiles      bool
}

// New returns the Security of the settings.
func New(s Settings) *Security {
	return &Security{sealer: newSealer(s.SigningKeys, s.AESGCM), items: s.Items, disabled: s.Disabled, allowUnmanaged: s.AllowUnmanaged,
		denyFiles: s.DenyFiles}
}

// Owner is whom a response made for the caller belongs to (resolve_resource_owner_id): its user, or
// the key itself for one with neither a user nor a team; "" for a team's key without a user, whose
// responses are the team's.
func Owner(auth hook.UserAPIKeyAuth) string {
	switch {
	case auth.UserID != "":
		return auth.UserID
	case auth.TeamID != "" || auth.APIKeyHash == "":
		return ""
	}
	return keyOwner + auth.APIKeyHash
}

// Addressed is the id of a response a caller may address.
type Addressed struct {
	// ID is the id the router made (llm.EncodeResponseID), or the provider's.
	ID string
	// Held is the encrypted id the caller sent for it, "" for one that was not encrypted.
	Held string
	// Maker is whom the response was made for, as far as its id says it: nobody when neither a user, a team nor a
	// key is known.
	Maker Maker
	// Unproven is whether the response may have what is others' (a container its call ran in): its maker is not known,
	// or it goes on from what is not known to be its maker's. An encrypted id says so, and so does every id for a
	// response that goes on from this one.
	Unproven bool
}

// Maker is the user and the team of a caller, or its key when it has neither.
type Maker struct{ UserID, TeamID, KeyHash string }

// Auth is the caller as its records name it (see RecordItems).
func (m Maker) Auth() hook.UserAPIKeyAuth {
	return hook.UserAPIKeyAuth{UserID: m.UserID, TeamID: m.TeamID, APIKeyHash: m.KeyHash}
}

// Authorize returns the response the caller addresses by id, or a 403 when the response is another's
// or no one is known to own it (authorize_response_id).
func (s *Security) Authorize(id string, auth hook.UserAPIKeyAuth) (Addressed, error) {
	if s == nil {
		return Addressed{ID: id}, nil
	}
	admin := auth.UserRole == hook.RoleProxyAdmin
	r, ok := s.open(id)
	if !ok {
		if admin || s.disabled || s.allowUnmanaged || !s.sealer.ready() {
			return Addressed{ID: id, Unproven: true}, nil
		}
		return Addressed{}, unmanaged()
	}
	if !admin && !s.disabled {
		switch {
		case r.user == "" && r.team == "":
			return Addressed{}, unowned()
		case r.user != "" && !r.madeFor(auth):
			return Addressed{}, notOwned("user")
		case r.team != "" && r.team != auth.TeamID:
			return Addressed{}, notOwned("team")
		}
	}
	return Addressed{ID: r.id, Held: id, Maker: r.maker(), Unproven: r.unproven}, nil
}

// Proven is whether a call of the caller that goes on from the response goes on from what is its own. Another's, a
// team-mate's or one the admin may address, can have a container nobody has a record of: where these may be named, a
// record for the caller would take it from its maker.
func (s *Security) Proven(a Addressed, auth hook.UserAPIKeyAuth) bool {
	return !a.Unproven && (s == nil || !s.allowUnmanaged || a.Maker.TeamID == auth.TeamID && itemOwner(a.Maker.Auth()) == itemOwner(auth))
}

// Mark is kept with an answer in the response cache, under the entry's name, when the call that made it went on from what
// is its caller's alone (see Proven).
func (s *Security) Mark(entry string, auth hook.UserAPIKeyAuth) string {
	if !s.Protects() {
		return ""
	}
	return mark(s.sealer.itemKeys[0], entry, auth)
}

// Marked is whether mk says so of the entry for this caller. An entry without one, an earlier version's or LiteLLM's,
// says nothing of its answer.
func (s *Security) Marked(mk, entry string, auth hook.UserAPIKeyAuth) bool {
	return s.Protects() && slices.ContainsFunc(s.sealer.itemKeys, func(key [32]byte) bool { return mk == mark(key, entry, auth) })
}

func mark(key [32]byte, entry string, auth hook.UserAPIKeyAuth) string {
	return hashItem(key, fmt.Sprintf("answer %q", []string{entry, itemOwner(auth), auth.TeamID}))
}

// AuthorizeComparison authorizes the response a Responses request compares its prompt cache use with
// (prompt_cache_options.comparison_response_id, which extra_body overrides), and names it in body as the
// router did.
func (s *Security) AuthorizeComparison(body map[string]any, auth hook.UserAPIKeyAuth) error {
	const field = "prompt_cache_options"
	extra, _ := body["extra_body"].(map[string]any)
	in := body
	if _, overrides := extra[field]; overrides {
		in = maps.Clone(extra)
	}
	options, _ := in[field].(map[string]any)
	id, ok := options["comparison_response_id"].(string)
	if !ok {
		return nil
	}
	addressed, err := s.Authorize(id, auth)
	if err != nil {
		return err
	}
	options = maps.Clone(options)
	options["comparison_response_id"] = addressed.ID
	in[field] = options
	if _, overrides := extra[field]; overrides {
		body["extra_body"] = in
	}
	return nil
}

// Protects is whether the ids the callers get are encrypted.
func (s *Security) Protects() bool { return s != nil && !s.disabled && s.sealer.ready() }

// Advertise is the id the caller gets for the response the router made id for, encrypted afresh, but the
// one it holds when that is the response it addressed; logged is the fresh one, which LiteLLM logs either
// way. Both are id itself when the ids are not protected. Two responses are the same when the provider's ids
// are, whichever deployments answered them (_names_the_same_response). addressed.Unproven is whether the response is.
func (s *Security) Advertise(id string, addressed Addressed, auth hook.UserAPIKeyAuth) (sent, logged string) {
	if !s.Protects() {
		return id, id
	}
	logged = s.seal(id, auth, addressed.Unproven)
	if addressed.Held != "" && llm.OriginalResponseID(id) == llm.OriginalResponseID(addressed.ID) {
		return addressed.Held, logged
	}
	return logged, logged
}

func (s *Security) seal(id string, auth hook.UserAPIKeyAuth, unproven bool) string {
	of := managedType
	if unproven {
		of = unprovenType
	}
	user, own := Owner(auth), needsOwnKey(auth)
	if own {
		id, user, auth.TeamID = url.QueryEscape(id), url.QueryEscape(user), url.QueryEscape(auth.TeamID)
	}
	return idPrefix + s.sealer.seal(managedPrefix+of+"response_id:"+id+userField+user+teamField+auth.TeamID, own)
}

// needsOwnKey reports whether an id that says the user and team of auth as they are would be read as another's:
// by LiteLLM, which splits at every ";" and takes what follows the last name of a field, or as the id of a key's
// response. Such an id is encrypted with a key of meteor-llm's own (see sealer), and its values are escaped:
// the key tells that they are, which no value could, as LiteLLM writes any value as it is.
func needsOwnKey(auth hook.UserAPIKeyAuth) bool {
	for _, v := range []string{auth.UserID, auth.TeamID} {
		if strings.Contains(v, ";") || strings.Contains(v, "user_id:") || strings.Contains(v, "team_id:") {
			return true
		}
	}
	return strings.HasPrefix(auth.UserID, keyOwner)
}

// record is what an encrypted id says: the id the router made, and whom the response was made for. own is
// whether it is encrypted with meteor-llm's own key, unproven what Addressed.Unproven is.
type record struct {
	id, user, team string
	own, unproven  bool
}

// madeFor reports whether the response was made for the user of auth, or for its key.
func (r record) madeFor(auth hook.UserAPIKeyAuth) bool {
	if r.own || strings.HasPrefix(r.user, keyOwner) && auth.UserID != "" {
		// a user's id is not a key's owner, whatever it says
		return r.own && r.user == auth.UserID
	}
	return r.user == Owner(auth)
}

func (r record) maker() Maker {
	if key, ok := strings.CutPrefix(r.user, keyOwner); ok && !r.own {
		return Maker{TeamID: r.team, KeyHash: key}
	}
	return Maker{UserID: r.user, TeamID: r.team}
}

// open reads an encrypted id (_decrypt_response_id): what stands between its first "resp_" and the next, or
// the end, as LiteLLM encrypts ids to text that has a "resp_" in it, though it cannot read those.
// ok is false for any other id.
func (s *Security) open(id string) (r record, ok bool) {
	_, rest, found := strings.Cut(id, idPrefix)
	if !found {
		return record{}, false
	}
	sealed, _, more := strings.Cut(rest, idPrefix)
	text, own, ok := s.sealer.open(sealed)
	if !ok && more {
		text, own, ok = s.sealer.open(rest)
	}
	if !ok || !strings.HasPrefix(text, managedPrefix) {
		return record{}, false
	}
	parts := strings.Split(text, ";")
	r = record{id: parts[0], own: own, unproven: strings.HasPrefix(text, managedPrefix+unprovenType)}
	if _, after, found := strings.CutLast(r.id, "response_id:"); found {
		r.id = after
	}
	if own {
		return r, r.unescape(parts)
	}
	if len(parts) != 3 || !strings.HasPrefix(";"+parts[1], userField) || !strings.HasPrefix(";"+parts[2], teamField) {
		// a LiteLLM wrote a user or team id with a ";" in it: where it ends is not known, nor whose it is
		return r, true
	}
	r.user, r.team = parts[1][len(userField)-1:], parts[2][len(teamField)-1:]
	return r, true
}

// unescape reads the escaped fields of an id of meteor-llm's own.
func (r *record) unescape(parts []string) bool {
	if len(parts) != 3 {
		return false
	}
	var errs [3]error
	r.id, errs[0] = url.QueryUnescape(r.id)
	r.user, errs[1] = url.QueryUnescape(strings.TrimPrefix(";"+parts[1], userField))
	r.team, errs[2] = url.QueryUnescape(strings.TrimPrefix(";"+parts[2], teamField))
	return errors.Join(errs[:]...) == nil
}
