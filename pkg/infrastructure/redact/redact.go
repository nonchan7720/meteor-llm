// Package redact keeps the credentials of an endpoint out of the proxy's own log.
package redact

import (
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/secret"
)

const (
	mark    = "REDACTED"
	invalid = "the endpoint is not a valid URL"
	// invalidURL is a URL of a text that cannot be read
	invalidURL = "(not a valid URL)"

	// minSecret is the length of the shortest value looked for outside a URL: a shorter one is no
	// credential, and would be found in any text.
	minSecret = 4

	maxAnswer = 1 << 10 // of an answer that the log shows
	maxRead   = 1 << 16 // of an answer
)

// Endpoint is where a client sends to, as the log may show it.
type Endpoint struct {
	url     string
	invalid bool // it cannot be parsed
	secrets []string
}

// New is the endpoint a client is configured with. credentials are the values it sends there (a key,
// the values of its headers).
func New(endpoint string, credentials ...string) Endpoint {
	u, err := url.Parse(endpoint)
	if err != nil || hidesUserinfo(endpoint) {
		return Endpoint{url: "(" + invalid + ")", invalid: true}
	}
	e := Endpoint{url: maskURL(endpoint)}
	add := func(values ...string) {
		for _, v := range values {
			// a header is sent without the space around it
			if v = strings.TrimSpace(v); len(v) >= minSecret && !slices.Contains(e.secrets, v) {
				e.secrets = append(e.secrets, v)
			}
		}
	}
	for _, c := range credentials {
		add(c, unescaped(c))
		// the scheme of an Authorization is no part of the secret
		scheme, rest, _ := strings.Cut(strings.TrimSpace(c), " ")
		add(rest)
		if basic, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest)); err == nil && strings.EqualFold(scheme, "Basic") {
			name, password, _ := strings.Cut(string(basic), ":")
			add(name, password)
		}
		// nor are the names in a Cookie
		for _, m := range pair.FindAllStringSubmatch(c, -1) {
			add(m[1], m[2])
		}
	}
	if m := userinfo.FindStringSubmatch(endpoint); m != nil {
		name, password, _ := strings.Cut(m[2], ":")
		add(m[2], name, password, unescaped(name), unescaped(password))
		add(base64.StdEncoding.EncodeToString([]byte(unescaped(name) + ":" + unescaped(password)))) // as it is sent
	}
	for item := range strings.SplitSeq(u.RawQuery+"&"+u.EscapedFragment(), "&") {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			v = k
		}
		add(v)
		if plain, err := url.QueryUnescape(v); err == nil {
			add(plain)
		}
	}
	add(u.Fragment, u.EscapedFragment())
	for _, m := range pathParam.FindAllStringSubmatch(endpoint, -1) {
		add(m[2], unescaped(m[2]))
	}
	return e
}

// hidesUserinfo is whether u has an "@" behind no place where a URL has its user info, so that anything
// before it may be a password: url.Parse takes https:/user:password@host for a URL with none. An "@" is
// part of a path behind a host of HTTP only.
func hidesUserinfo(u string) bool {
	if !strings.Contains(u, "@") || userinfo.MatchString(u) {
		return false
	}
	p, err := url.Parse(u)
	return err != nil || p.Host == "" || p.Scheme != "http" && p.Scheme != "https"
}

// Headers are the credentials for New of the headers sent to an endpoint: their values, but for the
// Content-Type's. A name that is none ("Authorization: Bearer ..." before a "=") may hold one too, and
// net/http's error quotes it.
func Headers(headers map[string]string) []string {
	var out []string
	for k, v := range headers {
		if !strings.EqualFold(k, "Content-Type") {
			out = append(out, v)
		}
		if strings.ContainsAny(k, ": \t") {
			out = append(out, k)
		}
	}
	return out
}

func unescaped(s string) string {
	if plain, err := url.PathUnescape(s); err == nil {
		return plain
	}
	return s
}

// URL is the endpoint without its user info, the values of its query and its fragment. Its path is
// shown, but for its parameters: one that is a token cannot be told from another.
func (e Endpoint) URL() string {
	return e.url
}

// Text is s, a text about a request to the endpoint (an error, an answer), without the credentials, and
// with the URLs in it masked as URL masks them.
func (e Endpoint) Text(s string) string {
	return e.text(s, false)
}

func (e Endpoint) text(s string, cut bool) string {
	if e.invalid {
		// what a parser says of it quotes any part of it
		return invalid
	}
	// the credentials first: one that is a URL has a path that masking it as a URL would leave
	s = secret.Mask(s, e.secrets, cut)
	// net/url quotes any part of a URL it cannot read
	s = parseError.ReplaceAllString(s, invalidURL)
	s = quoted.ReplaceAllStringFunc(s, func(q string) string {
		m := quoted.FindStringSubmatch(q)
		if m[1] == "" && !reference.MatchString(m[2]) {
			return q
		}
		return m[1] + `"` + shown(m[2]) + `"`
	})
	s = plainURL.ReplaceAllStringFunc(s, shown)
	// a URL without its host, or with \/ for each slash
	s = authority.ReplaceAllString(s, "${1}"+mark+"@")
	return query.ReplaceAllStringFunc(s, maskURL)
}

// Mask is s without the credentials alone: the other URLs in it stay as they are. cut says that s ends
// too early.
func (e Endpoint) Mask(s string, cut bool) string {
	return secret.Mask(s, e.secrets, cut)
}

// Error is err with the text Text makes of its own; nil stays nil. It does not wrap err, whose text is
// not for the log.
func (e Endpoint) Error(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(e.Text(err.Error()))
}

// Answer is the start of an answer of the endpoint, which may quote the request.
func (e Endpoint) Answer(body io.Reader) string {
	// masked before it is cut, so no credential is cut to a part that is not recognized
	b, err := io.ReadAll(io.LimitReader(body, maxRead))
	cut := err != nil || len(b) == maxRead
	s := e.text(string(b), cut)
	if cut {
		// the end read may be the start of a URL
		if i := strings.LastIndexAny(s, " \t\r\n\"") + 1; authorityStart.MatchString(s[i:]) {
			s = s[:i]
		}
	}
	return s[:min(len(s), maxAnswer)]
}

var (
	// userinfo is the start of a URL up to its host. A gRPC target may have no scheme, or its resolver's
	// with an authority before the address (dns://10.0.0.1/user:password@host).
	userinfo = regexp.MustCompile(`^((?i:passthrough|dns|unix|unix-abstract|vsock|xds|ipv4|ipv6):(?://(?:[^/?#@]*/)?)?/*|` +
		`(?:[a-zA-Z][a-zA-Z0-9+.-]*:)?//)?([^/?#]*)@`)

	// pathParam is a parameter in the path of a URL (/v1;token=...).
	pathParam = regexp.MustCompile(`;([^=;/?#]*=)([^;/?#]*)`)

	// pair is a named part of a header's value (session=...; token="...").
	pair = regexp.MustCompile(`[^\s=;,"]+=(?:"([^"]*)|([^\s;,"]+))`)

	// quoted is a quoted text, with what net/http and net/url write before a URL.
	quoted = regexp.MustCompile(`((?:[A-Z][a-z]+|Location header) )?"((?:[^"\\]|\\.)*)"`)
	// parseError is url.Parse's.
	parseError = regexp.MustCompile(`(?s)parse "(?:[^"\\]|\\.)*": .*`)
	// reference is the start of a quoted text that is a URL, with a host or without.
	reference = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]*:/)?/`)
	plainURL  = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://(?:[^\s"<>\\]|\\.)+`)

	authority      = regexp.MustCompile(`((?:\\*/){2})[^\s"'<>/?#\\]+@`)
	authorityStart = regexp.MustCompile(`(?:\\*/){2}`)
	query          = regexp.MustCompile(`[?#][^\s"'<>?#=]*=[^\s"'<>]*`)
)

// shown is a URL in a text, as the log may show it.
func shown(u string) string {
	if hidesUserinfo(u) {
		return invalidURL
	}
	return maskURL(u)
}

func maskURL(u string) string {
	u, fragment, _ := strings.Cut(userinfo.ReplaceAllString(u, "${1}"+mark+"@"), "#")
	u, query, _ := strings.Cut(u, "?")
	u = pathParam.ReplaceAllString(u, ";${1}"+mark)
	if query != "" {
		items := strings.Split(query, "&")
		for i, item := range items {
			if k, _, ok := strings.Cut(item, "="); ok {
				items[i] = k + "=" + mark
			} else if item != "" {
				items[i] = mark
			}
		}
		u += "?" + strings.Join(items, "&")
	}
	if fragment != "" {
		u += "#" + mark
	}
	return u
}
