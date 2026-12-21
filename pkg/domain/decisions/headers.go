package decisions

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Header is one header LiteLLM sends upstream. Headers keep their order and their names' case: a
// header list is a Python dict, where "X-A" and "x-a" are two names.
type Header struct {
	Name, Value string
}

// DangerZonePrefix starts the names of TypeSafe's opt-in headers
// (TYPESAFE_DANGER_ZONE_HEADER_PREFIX), which LiteLLM's proxy forwards from the client to a
// typesafe deployment.
const DangerZonePrefix = "typesafe-danger-zone-"

// imagesHeader is the opt-in header of images (assets and box questions).
const imagesHeader = DangerZonePrefix + "images"

var (
	headerName  = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	headerValue = regexp.MustCompile(`^[\t\x20-\x7e]*$`)
	// headerLabelEnd ends the part of a header name an error message shows (_HEADER_LABEL_END):
	// LiteLLM leaves the rest out, in case it is a secret.
	headerLabelEnd = regexp.MustCompile(`[` + ws + `:]`)
)

// ExtraHeaders is the extra_headers of a request as LiteLLM sends them upstream
// (decisions/call.py _request_extra_headers): raw is the extra_headers value asystemone receives,
// a decoded JSON value (encoding/json's or a json.RawMessage) or nil. A false value (null, {}, [],
// "", 0) is no header. Each name must be an HTTP token and each value a string of visible ASCII,
// spaces and tabs; spaces and tabs around a value are cut. With dropParams the headers that are
// not are left out; without, they fail the request (400).
func ExtraHeaders(raw any, dropParams bool) ([]Header, error) {
	v, err := jsonValue(raw)
	if err != nil {
		return nil, badRequest(invalidRequestPrefix + "extra_headers: not JSON")
	}
	if !truthy(v) {
		return nil, nil
	}
	o, ok := v.(object)
	if !ok {
		if dropParams {
			return nil, nil
		}
		return nil, issues{{"extra_headers", "expected an object of header names and values, got " + kind(v)}}.invalid()
	}
	var out []Header
	var is issues
	for _, m := range o {
		loc := joinLoc("extra_headers", headerLabelEnd.Split(m.key, 2)[0])
		ok := true
		if !headerName.MatchString(m.key) {
			is.add(loc, "a header name must be an HTTP token")
			ok = false
		}
		s, isText := m.val.(string)
		switch {
		case !isText:
			is.add(loc, "a header value must be a string, got "+kind(m.val))
			ok = false
		case !headerValue.MatchString(s):
			is.add(loc, "a header value can hold only visible ASCII characters, spaces and tabs")
			ok = false
		}
		if ok {
			out = append(out, Header{m.key, strings.Trim(s, " \t")}) // the names of an object are unique
		}
	}
	if len(is) > 0 && !dropParams {
		return nil, is.invalid()
	}
	return out, nil
}

// DangerZoneHeaders are the client's typesafe-danger-zone-* request headers, which LiteLLM's proxy
// forwards to a typesafe deployment (add_provider_specific_headers_to_request), named in lower
// case as the proxy reads them, sorted.
func DangerZoneHeaders(client http.Header) []Header {
	var out []Header
	for name, values := range client {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, DangerZonePrefix) && len(values) > 0 {
			out = setHeader(out, lower, values[len(values)-1])
		}
	}
	slices.SortFunc(out, func(a, b Header) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// MergeHeaders is the headers of a call to a decisions provider (decisions_outbound_headers): the
// extra headers, then the forwarded ones over them ({**extra, **forwarded}).
func MergeHeaders(extra, forwarded []Header) []Header {
	out := slices.Clone(extra)
	for _, h := range forwarded {
		out = setHeader(out, h.Name, h.Value)
	}
	return out
}

// RequestHeaders is what LiteLLM sends upstream (BaseDecisionsConfig.validate_environment): the
// headers, less any Authorization and Content-Type, then a Bearer apiKey and JSON's content type.
func RequestHeaders(headers []Header, apiKey string) []Header {
	out := make([]Header, 0, len(headers)+2)
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "authorization", "content-type":
		default:
			out = append(out, h)
		}
	}
	return append(out, Header{"Authorization", "Bearer " + apiKey}, Header{"Content-Type", "application/json"})
}

// setHeader sets name in headers as a Python dict's item assignment does.
func setHeader(headers []Header, name, value string) []Header {
	for i, h := range headers {
		if h.Name == name {
			headers[i].Value = value
			return headers
		}
	}
	return append(headers, Header{name, value})
}

// takesImages reports whether the headers opt in to TypeSafe's images (supports_assets): one named
// typesafe-danger-zone-images, in any case, says true.
func takesImages(headers []Header) bool {
	for _, h := range headers {
		if strings.ToLower(h.Name) == imagesHeader && strings.ToLower(pytext.Strip(h.Value)) == "true" {
			return true
		}
	}
	return false
}

// jsonValue is raw, a decoded JSON value or JSON text, as a value of this package.
func jsonValue(raw any) (any, error) {
	switch x := raw.(type) {
	case json.RawMessage:
		if len(x) == 0 {
			return nil, nil
		}
		return decode(x)
	case []byte:
		if len(x) == 0 {
			return nil, nil
		}
		return decode(x)
	}
	return fromGo(raw), nil
}

// truthy is Python's truthiness of a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case object:
		return len(x) > 0
	case json.Number:
		return pyFloat(x) != 0
	}
	return true
}
