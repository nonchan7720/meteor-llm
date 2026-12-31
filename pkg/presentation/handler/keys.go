package handler

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

// Keys serves LiteLLM's key management routes.
type Keys struct {
	auth    *auth.Authenticator
	service *keyadmin.Service
}

// NewKeys returns the handler of the key routes; s is nil without a key database.
func NewKeys(a *auth.Authenticator, s *keyadmin.Service) *Keys {
	return &Keys{auth: a, service: s}
}

// Register adds the routes to mux.
func (h *Keys) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /key/generate", h.route(h.generate, nil))
	mux.HandleFunc("POST /key/update", h.route(h.update, nil))
	mux.HandleFunc("POST /key/delete", h.route(h.delete, nil))
	// a key may read its own info; info checks which key is asked for
	mux.HandleFunc("GET /key/info", h.route(h.info, func(*http.Request, hook.UserAPIKeyAuth) error { return nil }))
	mux.HandleFunc("GET /key/list", h.route(h.list, func(*http.Request, hook.UserAPIKeyAuth) error {
		return &hook.ProxyError{StatusCode: http.StatusForbidden, Type: "bad_request_error", Param: "user_id",
			Message: "You are not authorized to access this endpoint. No 'user_id' is associated with your API key."}
	}))
	mux.HandleFunc("POST /key/block", h.route(h.block(true), nil))
	mux.HandleFunc("POST /key/unblock", h.route(h.block(false), nil))
}

type keyRoute func(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error

// route authenticates the caller and runs the route for the master key; a virtual key gets what
// nonAdmin answers, or LiteLLM's 401 when nonAdmin is nil.
func (h *Keys) route(route keyRoute, nonAdmin func(*http.Request, hook.UserAPIKeyAuth) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := h.auth.Authenticate(r.Context(), KeyCredential(r))
		if err == nil && who.UserRole != hook.RoleProxyAdmin {
			if nonAdmin == nil {
				err = apierror.Unauthorized(fmt.Sprintf("Authentication Error, Only proxy admin can be used to generate, delete, update info for new keys/users/teams. Route=%s. Your role=%s. Your user_id=%s",
					r.URL.Path, cmp.Or(who.UserRole, "unknown"), maskUserID(cmp.Or(who.UserID, "unknown"))))
			} else {
				err = nonAdmin(r, who)
			}
		}
		if err == nil && h.service == nil {
			err = &hook.HTTPError{StatusCode: http.StatusInternalServerError, Detail: "No key database: set general_settings.database_url (or DATABASE_URL) to manage keys."}
		}
		if err == nil {
			err = route(w, r, who)
		}
		if v, ok := errors.AsType[*validationError](err); ok {
			apierror.WriteJSON(w, http.StatusUnprocessableEntity, v.body())
		} else if err != nil {
			apierror.WriteOpenAI(w, err)
		}
	}
}

func (h *Keys) generate(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, generateFields)
	if err != nil {
		return err
	}
	if err := keyType(body.str("key_type")); err != nil {
		return err
	}
	in := keyadmin.GenerateInput{
		Secret: body.str("key"), KeyAlias: body.str("key_alias"), UserID: body.str("user_id"), TeamID: body.str("team_id"),
		Metadata: body.object("metadata"), ObjectPermission: body.permission(true), Blocked: body.boolean("blocked"), By: who.UserID,
	}
	if body.m["duration"] != nil {
		in.Duration = new(body.str("duration"))
	}
	got, err := h.service.Generate(r.Context(), in)
	if err != nil {
		return err
	}
	out := keyJSON(got.Key, zulu)
	out["key"] = got.Secret
	out["token_id"] = got.Key.Token
	// LiteLLM answers these as null: the duration it has turned into expires, the permission into a record
	out["duration"], out[permissionField] = nil, nil
	apierror.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Keys) update(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, updateFields)
	if err != nil {
		return err
	}
	for _, f := range permissionFields {
		if v, set := body.object(permissionField)[f.name]; set && v == nil {
			return keyBadRequest(permissionField + "." + f.name + " must be a list: send [] to empty it")
		}
	}
	in := keyadmin.UpdateInput{Key: body.str("key"), Metadata: body.object("metadata"), ObjectPermission: body.permission(false), Blocked: body.boolean("blocked"), By: who.UserID,
		UserID: body.optionalStr("user_id"), TeamID: body.optionalStr("team_id")}
	alias := body.str("key_alias")
	switch {
	case in.Key == "" && alias == "":
		return invalidBody("either key or key_alias must be provided")
	case in.Key == "":
		in.KeyAlias = alias
	case body.has("key_alias"):
		in.NewKeyAlias = &alias
	}
	if body.has("duration") {
		// null and "-1" make the key never expire; "" leaves it as it is
		if d := body.m["duration"]; d == nil || d == "-1" {
			in.ClearDuration = true
		} else {
			in.Duration = new(body.str("duration"))
		}
	}
	k, err := h.service.Update(r.Context(), in)
	if err != nil {
		return err
	}
	out := keyJSON(k, offset)
	out["key"] = cmp.Or(in.Key, k.Token)
	apierror.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Keys) delete(w http.ResponseWriter, r *http.Request, _ hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, deleteFields)
	if err != nil {
		return err
	}
	keys, aliases := body.strings("keys"), body.strings("key_aliases")
	if len(keys) == 0 && len(aliases) == 0 {
		return invalidBody("At least one of 'keys' or 'key_aliases' must be provided.")
	}
	deleted, err := h.service.Delete(r.Context(), keys, aliases)
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"deleted_keys": deleted})
	return nil
}

func (h *Keys) info(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
	// without ?key= the caller's own key
	key := cmp.Or(r.URL.Query().Get("key"), who.APIKeyHash)
	if who.UserRole != hook.RoleProxyAdmin && keyadmin.Token(key) != who.APIKeyHash {
		return &hook.ProxyError{StatusCode: http.StatusForbidden, Type: "auth_error",
			Message: "You are not allowed to access this key's info. Your role=internal_user"}
	}
	k, err := h.service.Info(r.Context(), key)
	if err != nil {
		return err
	}
	info := keyJSON(k, offset)
	delete(info, "token")
	info["status"] = k.Status(h.service.Now())
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"key": key, "info": info})
	return nil
}

func (h *Keys) list(w http.ResponseWriter, r *http.Request, _ hook.UserAPIKeyAuth) error {
	q, err := readListQuery(r)
	if err != nil {
		return err
	}
	p, err := h.service.List(r.Context(), q.in)
	if err != nil {
		return err
	}
	keys := make([]any, len(p.Keys))
	for i, k := range p.Keys {
		if q.full {
			keys[i] = keyJSON(k, zulu)
		} else {
			keys[i] = k.Token
		}
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{
		"keys": keys, "total_count": p.TotalCount, "current_page": p.CurrentPage, "total_pages": p.TotalPages,
	})
	return nil
}

func (h *Keys) block(blocked bool) keyRoute {
	return func(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
		body, err := readKeyBody(w, r, blockFields)
		if err != nil {
			return err
		}
		k, err := h.service.SetBlocked(r.Context(), body.str("key"), blocked, who.UserID)
		if err != nil {
			return err
		}
		out := keyJSON(k, zulu)
		// as LiteLLM's answer, which does not read it
		out[permissionField] = nil
		apierror.WriteJSON(w, http.StatusOK, out)
		return nil
	}
}

// keyType accepts the key types that give a key what keys here have: the LLM routes.
func keyType(t string) error {
	switch t {
	case "", "default", "llm_api":
		return nil
	}
	return keyBadRequest(`key_type must be "default" or "llm_api": keys here call the LLM routes only`)
}

// timeStyle is how a route writes times: LiteLLM's routes differ.
type timeStyle bool

const (
	zulu   timeStyle = true  // 2026-12-16T13:46:44.814000Z
	offset timeStyle = false // 2026-12-16T13:46:44.814000+00:00
)

// keyJSON is a stored key as LiteLLM's routes show it.
func keyJSON(k apikey.Key, style timeStyle) map[string]any {
	metadata := k.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	var permission any
	if p := k.ObjectPermission; p.Set() {
		// LiteLLM shows a list that is not set as an empty one
		lists := map[string]any{vectorStoresField: append([]string{}, p.VectorStores...)}
		if p.Files != nil {
			lists[filesField] = p.Files
		}
		permission = lists
	}
	return map[string]any{
		"token":      k.Token,
		"key_name":   k.KeyName,
		"key_alias":  nullable(k.KeyAlias),
		"expires":    timeJSON(k.ExpiresAt, style),
		"user_id":    nullable(k.UserID),
		"team_id":    nullable(k.TeamID),
		"metadata":   metadata,
		"blocked":    k.Blocked,
		"created_at": timeJSON(&k.CreatedAt, style),
		"updated_at": timeJSON(&k.UpdatedAt, style),
		"created_by": nullable(k.CreatedBy),
		"updated_by": nullable(k.UpdatedBy),

		permissionField: permission,
	}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// timeJSON is t as Python's isoformat() writes a UTC time: microseconds unless there are none.
func timeJSON(t *time.Time, style timeStyle) any {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	s := u.Format("2006-01-02T15:04:05")
	if us := u.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	if style == zulu {
		return s + "Z"
	}
	return s + "+00:00"
}

func keyBadRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: message}
}

// maskUserID is LiteLLM's RouteChecks._mask_user_id: the first six and last two characters.
func maskUserID(id string) string {
	switch {
	case len(id) <= 4:
		return "***"
	case len(id) <= 8:
		return strings.Repeat("*", len(id))
	}
	return id[:6] + strings.Repeat("*", len(id)-8) + id[len(id)-2:]
}
