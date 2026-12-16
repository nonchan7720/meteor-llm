package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

// maxKeyBody is the largest body a key route accepts.
const maxKeyBody = 1 << 20

// Keys serves LiteLLM's key management routes, for the master key only.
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
	mux.HandleFunc("POST /key/generate", h.admin(h.generate))
	mux.HandleFunc("POST /key/update", h.admin(h.update))
	mux.HandleFunc("POST /key/delete", h.admin(h.delete))
	mux.HandleFunc("GET /key/info", h.admin(h.info))
	mux.HandleFunc("GET /key/list", h.admin(h.list))
	mux.HandleFunc("POST /key/block", h.admin(h.block(true)))
	mux.HandleFunc("POST /key/unblock", h.admin(h.block(false)))
}

type keyRoute func(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error

// admin lets the master key through to the route, and answers its error.
func (h *Keys) admin(route keyRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := h.auth.Authenticate(r.Context(), APIKey(r))
		if err == nil && who.UserRole != hook.RoleProxyAdmin {
			err = apierror.Unauthorized(fmt.Sprintf("Authentication Error, Only proxy admin can be used to generate, delete, update info for new keys/users/teams. Route=%s. Your role=%s. Your user_id=%s",
				r.URL.Path, cmp.Or(who.UserRole, "unknown"), maskUserID(cmp.Or(who.UserID, "unknown"))))
		}
		if err == nil && h.service == nil {
			err = &hook.HTTPError{StatusCode: http.StatusInternalServerError, Detail: "No key database: set general_settings.database_url (or DATABASE_URL) to manage keys."}
		}
		if err == nil {
			err = route(w, r, who)
		}
		if err != nil {
			apierror.WriteOpenAI(w, err)
		}
	}
}

// keyFields are the fields a key route reads; any other field a request sets is refused, since keys
// here have no model, budget or rate limits to apply it to.
var (
	generateFields = []string{"key", "key_alias", "duration", "user_id", "team_id", "metadata", "blocked", "key_type"}
	updateFields   = []string{"key", "key_alias", "duration", "user_id", "team_id", "metadata", "blocked"}
)

func (h *Keys) generate(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, generateFields)
	if err != nil {
		return err
	}
	in := keyadmin.GenerateInput{By: who.UserID}
	if err := firstError(
		body.str("key", &in.Secret), body.str("key_alias", &in.KeyAlias), body.str("duration", &in.Duration),
		body.str("user_id", &in.UserID), body.str("team_id", &in.TeamID), body.object("metadata", &in.Metadata),
		body.boolean("blocked", &in.Blocked), body.keyType(),
	); err != nil {
		return err
	}
	got, err := h.service.Generate(r.Context(), in)
	if err != nil {
		return err
	}
	out := keyJSON(got.Key)
	delete(out, "token")
	out["key"] = got.Secret
	out["token_id"] = got.Key.Token
	apierror.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Keys) update(w http.ResponseWriter, r *http.Request, who hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, updateFields)
	if err != nil {
		return err
	}
	in := keyadmin.UpdateInput{By: who.UserID}
	var alias string
	if err := firstError(body.str("key", &in.Key), body.str("key_alias", &alias), body.object("metadata", &in.Metadata)); err != nil {
		return err
	}
	if in.Key == "" {
		in.KeyAlias = alias
	} else if body.has("key_alias") {
		in.NewKeyAlias = &alias
	}
	in.UserID, err = body.optionalStr("user_id")
	if err != nil {
		return err
	}
	if in.TeamID, err = body.optionalStr("team_id"); err != nil {
		return err
	}
	if v, set := body.m["duration"]; set {
		if v == nil || v == "-1" {
			in.ClearDuration = true
		} else if in.Duration, err = body.optionalStr("duration"); err != nil {
			return err
		}
	}
	if body.has("blocked") {
		var blocked bool
		if err := body.boolean("blocked", &blocked); err != nil {
			return err
		}
		in.Blocked = &blocked
	}
	k, err := h.service.Update(r.Context(), in)
	if err != nil {
		return err
	}
	out := keyJSON(k)
	out["key"] = cmp.Or(in.Key, k.Token)
	apierror.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Keys) delete(w http.ResponseWriter, r *http.Request, _ hook.UserAPIKeyAuth) error {
	body, err := readKeyBody(w, r, []string{"keys", "key_aliases"})
	if err != nil {
		return err
	}
	var keys, aliases []string
	if err := firstError(body.strings("keys", &keys), body.strings("key_aliases", &aliases)); err != nil {
		return err
	}
	deleted, err := h.service.Delete(r.Context(), keys, aliases)
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"deleted_keys": deleted})
	return nil
}

func (h *Keys) info(w http.ResponseWriter, r *http.Request, _ hook.UserAPIKeyAuth) error {
	key := r.URL.Query().Get("key")
	if key == "" {
		return keyBadRequest("key is required: the key or its hash, as ?key=")
	}
	k, err := h.service.Info(r.Context(), key)
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"key": key, "info": keyJSON(k)})
	return nil
}

func (h *Keys) list(w http.ResponseWriter, r *http.Request, _ hook.UserAPIKeyAuth) error {
	q := r.URL.Query()
	page, err := queryInt(q.Get("page"), "page", 1)
	if err != nil {
		return err
	}
	size, err := queryInt(q.Get("size"), "size", 10)
	if err != nil {
		return err
	}
	f := apikey.Filter{UserID: q.Get("user_id"), TeamID: q.Get("team_id"), KeyAlias: q.Get("key_alias")}
	p, err := h.service.List(r.Context(), f, page, size)
	if err != nil {
		return err
	}
	full := q.Get("return_full_object") == "true"
	keys := make([]any, len(p.Keys))
	for i, k := range p.Keys {
		if full {
			keys[i] = keyJSON(k)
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
		body, err := readKeyBody(w, r, []string{"key"})
		if err != nil {
			return err
		}
		var key string
		if err := body.str("key", &key); err != nil {
			return err
		}
		if key == "" {
			return keyBadRequest("key is required")
		}
		k, err := h.service.SetBlocked(r.Context(), key, blocked, who.UserID)
		if err != nil {
			return err
		}
		apierror.WriteJSON(w, http.StatusOK, keyJSON(k))
		return nil
	}
}

// keyJSON is a stored key as LiteLLM's routes show it.
func keyJSON(k apikey.Key) map[string]any {
	metadata := k.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	return map[string]any{
		"token":      k.Token,
		"key_name":   k.KeyName,
		"key_alias":  nullable(k.KeyAlias),
		"expires":    timeJSON(k.ExpiresAt),
		"user_id":    nullable(k.UserID),
		"team_id":    nullable(k.TeamID),
		"metadata":   metadata,
		"blocked":    k.Blocked,
		"created_at": timeJSON(&k.CreatedAt),
		"updated_at": timeJSON(&k.UpdatedAt),
		"created_by": nullable(k.CreatedBy),
		"updated_by": nullable(k.UpdatedBy),
	}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func timeJSON(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// keyBody is the JSON object of a key route's request.
type keyBody struct {
	m map[string]any
}

func readKeyBody(w http.ResponseWriter, r *http.Request, known []string) (keyBody, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxKeyBody))
	if err != nil {
		return keyBody{}, &hook.HTTPError{StatusCode: http.StatusRequestEntityTooLarge, Detail: "request body too large or unreadable: " + err.Error()}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return keyBody{}, keyBadRequest("invalid JSON body: the request body must be a JSON object")
	}
	var unsupported []string
	for k, v := range m {
		if !slices.Contains(known, k) && !unset(v) {
			unsupported = append(unsupported, k)
		}
	}
	if len(unsupported) > 0 {
		slices.Sort(unsupported)
		return keyBody{}, keyBadRequest("not supported on keys here (they carry no model, budget or rate limits): " + strings.Join(unsupported, ", "))
	}
	return keyBody{m: m}, nil
}

// unset reports whether a field LiteLLM accepts has the value it means by leaving it out.
func unset(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case json.Number:
		f, err := v.Float64()
		return err == nil && f == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func (b keyBody) has(name string) bool {
	_, ok := b.m[name]
	return ok
}

func (b keyBody) str(name string, to *string) error {
	switch v := b.m[name].(type) {
	case nil:
		return nil
	case string:
		*to = v
		return nil
	}
	return keyBadRequest(name + " must be a string")
}

func (b keyBody) optionalStr(name string) (*string, error) {
	if b.m[name] == nil {
		if b.has(name) {
			empty := ""
			return &empty, nil
		}
		return nil, nil
	}
	var s string
	if err := b.str(name, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (b keyBody) boolean(name string, to *bool) error {
	switch v := b.m[name].(type) {
	case nil:
		return nil
	case bool:
		*to = v
		return nil
	}
	return keyBadRequest(name + " must be true or false")
}

func (b keyBody) object(name string, to *map[string]any) error {
	switch v := b.m[name].(type) {
	case nil:
		return nil
	case map[string]any:
		*to = v
		return nil
	}
	return keyBadRequest(name + " must be an object")
}

func (b keyBody) strings(name string, to *[]string) error {
	switch v := b.m[name].(type) {
	case nil:
		return nil
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return keyBadRequest(name + " must be a list of strings")
			}
			*to = append(*to, s)
		}
		return nil
	}
	return keyBadRequest(name + " must be a list of strings")
}

// keyType accepts the key types that give a key what keys here have: the LLM routes.
func (b keyBody) keyType() error {
	switch b.m["key_type"] {
	case nil, "", "default", "llm_api":
		return nil
	}
	return keyBadRequest(`key_type must be "default" or "llm_api": keys here call the LLM routes only`)
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func queryInt(s, name string, def int) (int, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, keyBadRequest(name + " must be an integer")
	}
	return n, nil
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
