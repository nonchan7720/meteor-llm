// Package redact keeps the credentials of a callback's endpoint out of the proxy's own log.
package redact

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	mark    = "REDACTED"
	invalid = "the endpoint is not a valid URL"

	// minSecret is the length of the shortest value looked for outside a URL: a shorter one is no
	// credential, and would be found in any text.
	minSecret = 4

	maxAnswer = 1 << 10 // of an answer that the log shows
	maxRead   = 1 << 16 // of an answer
)

// Endpoint is where a callback sends to, as the log may show it.
type Endpoint struct {
	url     string
	invalid bool // it cannot be parsed
	secrets []string
}

// New is the endpoint a callback is configured with. credentials are the values it sends there (a key,
// the values of its headers).
func New(endpoint string, credentials ...string) Endpoint {
	u, err := url.Parse(endpoint)
	// url.Parse takes https:/user:password@host for a URL with no user info. An "@" is part of a path
	// behind a host of HTTP only.
	http := err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
	if err != nil || !http && strings.Contains(endpoint, "@") && !userinfo.MatchString(endpoint) {
		return Endpoint{url: "(" + invalid + ")", invalid: true}
	}
	e := Endpoint{url: maskURL(endpoint)}
	add := func(values ...string) {
		for _, v := range values {
			// also as a Go error and a JSON answer quote it
			quoted := strconv.Quote(v)
			encoded, _ := json.Marshal(v)
			e.secrets = append(e.secrets, v, quoted[1:len(quoted)-1], string(encoded[1:len(encoded)-1]))
		}
	}
	for _, c := range credentials {
		add(c)
		// the scheme of an Authorization is no part of the secret
		if _, secret, ok := strings.Cut(c, " "); ok {
			add(secret)
		}
	}
	if m := userinfo.FindStringSubmatch(endpoint); m != nil {
		name, password, _ := strings.Cut(m[2], ":")
		add(m[2], name, password, unescaped(name), unescaped(password))
		add(base64.StdEncoding.EncodeToString([]byte(unescaped(name) + ":" + unescaped(password)))) // as it is sent
	}
	for item := range strings.SplitSeq(u.RawQuery, "&") {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			v = k
		}
		add(v)
		if plain, err := url.QueryUnescape(v); err == nil {
			add(plain, url.QueryEscape(plain))
		}
	}
	add(u.Fragment, u.EscapedFragment())
	for _, m := range pathParam.FindAllStringSubmatch(endpoint, -1) {
		add(m[2], unescaped(m[2]))
	}
	e.secrets = slices.DeleteFunc(e.secrets, func(s string) bool { return len(s) < minSecret })
	// the longest first: one may hold another
	slices.SortFunc(e.secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return e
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

// Text is s, a text about a request to the endpoint (an error, an answer), with the URLs in it masked
// as URL masks them, and without the credentials.
func (e Endpoint) Text(s string) string {
	if e.invalid {
		// what a parser says of it quotes any part of it
		return invalid
	}
	s = quotedURL.ReplaceAllStringFunc(s, func(q string) string { return `"` + maskURL(q[1:len(q)-1]) + `"` })
	s = plainURL.ReplaceAllStringFunc(s, maskURL)
	for _, secret := range e.secrets {
		s = strings.ReplaceAll(s, secret, mark)
	}
	return s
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
	b, _ := io.ReadAll(io.LimitReader(body, maxRead))
	s := e.Text(string(b))
	if len(b) == maxRead {
		// the end read may be the start of a credential, or of a URL with one
		start := 0
		for _, secret := range e.secrets {
			for n := min(len(secret), len(s)); n > start; n-- {
				if strings.HasSuffix(s, secret[:n]) {
					start = n
				}
			}
		}
		s = s[:len(s)-start]
		if i := strings.LastIndexAny(s, " \t\r\n\"") + 1; strings.Contains(s[i:], "://") {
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

	quotedURL = regexp.MustCompile(`"[a-zA-Z][a-zA-Z0-9+.-]*://(?:[^"\\]|\\.)*"`)
	plainURL  = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://(?:[^\s"<>\\]|\\.)+`)
)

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
