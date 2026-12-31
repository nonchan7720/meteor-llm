package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/keyadmin"
)

// maxKeyBody is the largest body a key route accepts.
const maxKeyBody = 1 << 20

// validationError is FastAPI's 422 answer to a request its pydantic model refuses.
type validationError struct {
	details []validationDetail
}

type validationDetail struct {
	Loc  []any  `json:"loc"`
	Msg  string `json:"msg"`
	Type string `json:"type"`
}

func (e *validationError) Error() string {
	msgs := make([]string, len(e.details))
	for i, d := range e.details {
		msgs[i] = d.Msg
	}
	return "invalid request: " + strings.Join(msgs, "; ")
}

func (e *validationError) body() any {
	return struct {
		Detail []validationDetail `json:"detail"`
	}{e.details}
}

func (e *validationError) add(msg, typ string, loc ...any) {
	e.details = append(e.details, validationDetail{Loc: loc, Msg: msg, Type: typ})
}

func (e *validationError) orNil() error {
	if len(e.details) == 0 {
		return nil
	}
	return e
}

// invalidBody is the 422 of a model validator on the whole body.
func invalidBody(msg string) error {
	e := &validationError{}
	e.add("Value error, "+msg, "value_error", "body")
	return e
}

type fieldKind int

const (
	kindString fieldKind = iota
	kindDict
	kindBool
	kindStrings
	kindPermission
)

// keyField is a field of a key route's request model.
type keyField struct {
	name     string
	kind     fieldKind
	required bool
}

// The fields each key route reads; any other field a request sets is refused, since keys here have no
// model, budget or rate limits to apply it to.
var (
	generateFields = []keyField{{name: "key"}, {name: "key_alias"}, {name: "duration"}, {name: "user_id"}, {name: "team_id"},
		{name: "metadata", kind: kindDict}, {name: "blocked", kind: kindBool}, {name: "key_type"},
		{name: permissionField, kind: kindPermission}}
	updateFields = []keyField{{name: "key"}, {name: "key_alias"}, {name: "duration"}, {name: "user_id"}, {name: "team_id"},
		{name: "metadata", kind: kindDict}, {name: "blocked", kind: kindBool}, {name: permissionField, kind: kindPermission}}
	deleteFields = []keyField{{name: "keys", kind: kindStrings}, {name: "key_aliases", kind: kindStrings}}
	blockFields  = []keyField{{name: "key", required: true}}
)

// The fields of the object permission that are read: any other list of it that is set is refused, since a key here
// has nothing to apply it to.
const (
	permissionField   = "object_permission"
	vectorStoresField = "vector_stores"
	// filesField is meteor-llm's own
	filesField = "files"
)

var permissionFields = []keyField{{name: vectorStoresField, kind: kindStrings}, {name: filesField, kind: kindStrings}}

// keyBody is the JSON object of a key route's request, its fields of the types the route reads.
type keyBody struct {
	m map[string]any
}

// readKeyBody reads a key route's body as LiteLLM does: JSON, an object, the fields of their types.
func readKeyBody(w http.ResponseWriter, r *http.Request, fields []keyField) (keyBody, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxKeyBody))
	if err != nil {
		return keyBody{}, &hook.HTTPError{StatusCode: http.StatusRequestEntityTooLarge, Detail: "request body too large or unreadable: " + err.Error()}
	}
	if len(raw) == 0 {
		e := &validationError{}
		e.add("Field required", "missing", "body")
		return keyBody{}, e
	}
	if err := json.Unmarshal(raw, new(any)); err != nil {
		e := &validationError{}
		e.add("JSON decode error", "json_invalid", "body", decodeErrorPosition(raw, err))
		return keyBody{}, e
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v)
	m, ok := v.(map[string]any)
	if !ok {
		return keyBody{}, &hook.ProxyError{StatusCode: http.StatusBadRequest, Message: "Invalid JSON payload: expected an object",
			Type: "invalid_request_error", Param: "request_body"}
	}
	b := keyBody{m: m}
	if err := b.validate(fields); err != nil {
		return keyBody{}, err
	}
	return b, cmp.Or(b.refuseUnsupported(fields, ""), keyBody{m: b.object(permissionField)}.refuseUnsupported(permissionFields, permissionField+"."))
}

// decodeErrorPosition is where Python's json module reports a decode error: the index of the
// character it stopped at, or of the start of a value it could not read.
func decodeErrorPosition(raw []byte, err error) int {
	at := len(raw)
	if se, ok := errors.AsType[*json.SyntaxError](err); ok && !strings.HasPrefix(se.Error(), "unexpected end") {
		at = int(se.Offset) - 1
		if strings.Contains(se.Error(), "in literal") || strings.Contains(se.Error(), "in numeric literal") && at > 0 && raw[at-1] == '-' {
			for at > 0 && (raw[at-1] >= 'a' && raw[at-1] <= 'z' || raw[at-1] == '-') {
				at--
			}
		}
	}
	return utf8.RuneCount(raw[:max(at, 0)])
}

// validate checks the fields' types as pydantic does, and makes booleans of the values it reads as one.
func (b keyBody) validate(fields []keyField) error {
	e := &validationError{}
	b.check(e, fields, "body")
	return e.orNil()
}

// check adds what is wrong with the fields, which stand at the place in the request.
func (b keyBody) check(e *validationError, fields []keyField, place ...any) {
	at := func(more ...any) []any { return slices.Concat(place, more) }
	for _, f := range fields {
		v, set := b.m[f.name]
		if !set {
			if f.required {
				e.add("Field required", "missing", at(f.name)...)
			}
			continue
		}
		if v == nil && !f.required {
			continue
		}
		switch f.kind {
		case kindString:
			if _, ok := v.(string); !ok {
				e.add("Input should be a valid string", "string_type", at(f.name)...)
			}
		case kindDict:
			if _, ok := v.(map[string]any); !ok {
				e.add("Input should be a valid dictionary", "dict_type", at(f.name)...)
			}
		case kindBool:
			if parsed, msg, typ := laxBool(v); msg != "" {
				e.add(msg, typ, at(f.name)...)
			} else {
				b.m[f.name] = parsed
			}
		case kindStrings:
			items, ok := v.([]any)
			if !ok {
				e.add("Input should be a valid list", "list_type", at(f.name)...)
				continue
			}
			for i, item := range items {
				if _, ok := item.(string); !ok {
					e.add("Input should be a valid string", "string_type", at(f.name, i)...)
				}
			}
		case kindPermission:
			lists, ok := v.(map[string]any)
			if !ok {
				e.add("Input should be a valid dictionary or object to extract fields from", "model_attributes_type", at(f.name)...)
				continue
			}
			keyBody{m: lists}.check(e, permissionFields, at(f.name)...)
		}
	}
}

// laxBool is v as pydantic's lax mode reads a boolean, or its error.
func laxBool(v any) (b bool, msg, typ string) {
	const unable = "Input should be a valid boolean, unable to interpret input"
	switch v := v.(type) {
	case bool:
		return v, "", ""
	case string:
		switch strings.ToLower(v) {
		case "1", "on", "t", "true", "y", "yes":
			return true, "", ""
		case "0", "off", "f", "false", "n", "no":
			return false, "", ""
		}
		return false, unable, "bool_parsing"
	case json.Number:
		switch f, err := v.Float64(); {
		case err == nil && f == 1:
			return true, "", ""
		case err == nil && f == 0:
			return false, "", ""
		}
		return false, unable, "bool_parsing"
	}
	return false, "Input should be a valid boolean", "bool_type"
}

// refuseUnsupported refuses the fields LiteLLM has that keys here do not, unless set to what leaving
// them out means.
func (b keyBody) refuseUnsupported(fields []keyField, prefix string) error {
	var unsupported []string
	for k, v := range b.m {
		if !slices.ContainsFunc(fields, func(f keyField) bool { return f.name == k }) && !unset(k, v) {
			unsupported = append(unsupported, prefix+k)
		}
	}
	if len(unsupported) > 0 {
		slices.Sort(unsupported)
		return keyBadRequest("not supported on keys here (they carry no model, budget or rate limits): " + strings.Join(unsupported, ", "))
	}
	return nil
}

// zeroByDefault are the number fields LiteLLM fills with 0 when left out. Of any other, 0 is a limit
// (no requests, no budget), which a key here cannot enforce.
var zeroByDefault = []string{"spend"}

// unset reports whether a field LiteLLM accepts has the value it means by leaving it out.
func unset(name string, v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case json.Number:
		f, err := v.Float64()
		return err == nil && f == 0 && slices.Contains(zeroByDefault, name)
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

// str is a string field, "" when unset or null.
func (b keyBody) str(name string) string {
	s, _ := b.m[name].(string)
	return s
}

// optionalStr is a string field, nil when unset and "" when null.
func (b keyBody) optionalStr(name string) *string {
	if !b.has(name) {
		return nil
	}
	return new(b.str(name))
}

// boolean is a boolean field, nil when unset or null.
func (b keyBody) boolean(name string) *bool {
	if v, ok := b.m[name].(bool); ok {
		return &v
	}
	return nil
}

func (b keyBody) object(name string) map[string]any {
	m, _ := b.m[name].(map[string]any)
	return m
}

func (b keyBody) strings(name string) []string {
	items, _ := b.m[name].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.(string))
	}
	return out
}

// permission is the object permission: a list left out, or null, is nil, or empty with whole.
func (b keyBody) permission(whole bool) (p apikey.ObjectPermission) {
	lists := keyBody{m: b.object(permissionField)}
	if lists.m[vectorStoresField] != nil || whole && lists.m != nil {
		p.VectorStores = lists.strings(vectorStoresField)
	}
	if lists.m[filesField] != nil {
		p.Files = lists.strings(filesField)
	}
	return p
}

// listQuery is what /key/list's query asks for.
type listQuery struct {
	in   keyadmin.ListInput
	full bool
}

// readListQuery reads /key/list's query, refused as FastAPI refuses it.
func readListQuery(r *http.Request) (listQuery, error) {
	q := r.URL.Query()
	e := &validationError{}
	out := listQuery{in: keyadmin.ListInput{Page: 1, Size: 10}}
	queryInt(e, q, "page", &out.in.Page, 1, 0)
	queryInt(e, q, "size", &out.in.Size, 1, 100)
	queryBool(e, q, "return_full_object", &out.full)
	queryBool(e, q, "substring_matching", &out.in.Filter.Substring)
	if err := e.orNil(); err != nil {
		return listQuery{}, err
	}
	out.in.Filter.UserID, out.in.Filter.KeyAlias, out.in.Filter.TeamID = q.Get("user_id"), q.Get("key_alias"), q.Get("team_id")
	out.in.Filter.Token, out.in.Filter.Search = q.Get("key_hash"), q.Get("search")
	out.in.Status, out.in.Expires = q.Get("status"), q.Get("expires")
	out.in.SortBy, out.in.SortOrder = q.Get("sort_by"), q.Get("sort_order")
	// keys here belong to no organization, project, agent or access group
	for _, name := range []string{"organization_id", "project_id", "agent_id", "access_group_id"} {
		if q.Get(name) != "" {
			out.in.Unmatched = true
		}
	}
	return out, nil
}

func queryInt(e *validationError, q map[string][]string, name string, to *int, least, most int) {
	v, ok := q[name]
	if !ok || len(v) == 0 {
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(v[0]))
	switch {
	case err != nil:
		e.add("Input should be a valid integer, unable to parse string as an integer", "int_parsing", "query", name)
	case n < least:
		e.add("Input should be greater than or equal to "+strconv.Itoa(least), "greater_than_equal", "query", name)
	case most > 0 && n > most:
		e.add("Input should be less than or equal to "+strconv.Itoa(most), "less_than_equal", "query", name)
	default:
		*to = n
	}
}

func queryBool(e *validationError, q map[string][]string, name string, to *bool) {
	v, ok := q[name]
	if !ok || len(v) == 0 {
		return
	}
	b, msg, typ := laxBool(v[0])
	if msg != "" {
		e.add(msg, typ, "query", name)
		return
	}
	*to = b
}
