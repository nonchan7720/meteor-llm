package upstream

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// LiteLLM sends what get_model_info asks a provider's server with httpx, which reads a URL its own
// way (httpx/_urlparse.py) before it sends it: the scheme and host lowercased, a default port
// dropped, "." and ".." path segments resolved, and what may not be written raw percent-encoded.
// httpxURL is that reading, so a server is sent the request target and Host httpx sends.

// errInvalidURL is httpx's InvalidURL.
var errInvalidURL = errors.New("invalid URL")

// maxURLLength is httpx's MAX_URL_LENGTH, in characters.
const maxURLLength = 65536

// httpxURL is httpx's ParseResult: its components, normalized.
type httpxURL struct {
	scheme, userinfo, host string
	// port is the port, -1 for none (or the scheme's default)
	port int
	path string
	// query and fragment are nil for none (no ? or #)
	query, fragment *string
}

const (
	unreservedChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
	subDelims       = "!$&'()*+,;="
)

// percentSafe is the printable ASCII but the excluded characters, as httpx's *_SAFE sets are made.
func percentSafe(excluded string) string {
	var b strings.Builder
	for c := byte(0x20); c < 0x7f; c++ {
		if strings.IndexByte(excluded, c) < 0 {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var (
	fragSafe     = percentSafe(" \"<>`")
	querySafe    = percentSafe(" \"#<>")
	pathSafe     = percentSafe(" \"#<>?`{}")
	userinfoSafe = percentSafe(" \"#<>?`{}/;=@[\\]^|")
	hostSafe     = subDelims + "\"`{}%|\\"

	urlRegex       = regexp.MustCompile(`\A(?:(?P<scheme>(?:[a-zA-Z][a-zA-Z0-9+.-]*)?):)?(?://(?P<authority>[^/?#]*))?(?P<path>[^?#]*)(?:\?(?P<query>[^#]*))?(?:#(?P<fragment>(?s:.*)))?`)
	authorityRegex = regexp.MustCompile(`\A(?:(?P<userinfo>.*)@)?(?P<host>\[.*\]|[^:@]*):?(?P<port>.*)?`)
	ipv4Style      = regexp.MustCompile(`\A[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+\z`)
	percentEscape  = regexp.MustCompile(`%[A-Fa-f0-9]{2}`)
)

// parseHTTPXURL is httpx's urlparse(url).
func parseHTTPXURL(url string) (httpxURL, error) {
	if !utf8.ValidString(url) {
		// what Python cannot encode (a surrogate the environment's bytes decode to)
		return httpxURL{}, fmt.Errorf("%w: not UTF-8", errInvalidURL)
	}
	if utf8.RuneCountInString(url) > maxURLLength {
		return httpxURL{}, fmt.Errorf("%w: URL too long", errInvalidURL)
	}
	for i, r := range url {
		if r < 0x20 || r == 0x7f {
			return httpxURL{}, fmt.Errorf("%w: non-printable ASCII character at %d", errInvalidURL, i)
		}
	}
	m := urlRegex.FindStringSubmatchIndex(url)
	group := func(i int) (string, bool) {
		if m[2*i] < 0 {
			return "", false
		}
		return url[m[2*i]:m[2*i+1]], true
	}
	scheme, _ := group(1)
	authority, _ := group(2)
	path, _ := group(3)
	query, hasQuery := group(4)
	frag, hasFrag := group(5)

	a := authorityRegex.FindStringSubmatchIndex(authority)
	agroup := func(i int) (string, bool) {
		if a[2*i] < 0 {
			return "", false
		}
		return authority[a[2*i]:a[2*i+1]], true
	}
	userinfo, _ := agroup(1)
	host, _ := agroup(2)
	port, hasPort := agroup(3)

	var u httpxURL
	u.scheme = strings.ToLower(scheme)
	u.userinfo = httpxQuote(userinfo, userinfoSafe)
	var err error
	if u.host, err = encodeHost(host); err != nil {
		return httpxURL{}, err
	}
	if u.port, err = normalizePort(port, hasPort, scheme); err != nil {
		return httpxURL{}, err
	}
	hasScheme, hasAuthority := u.scheme != "", u.userinfo != "" || u.host != "" || u.port >= 0
	if err := validatePath(path, hasScheme, hasAuthority); err != nil {
		return httpxURL{}, err
	}
	if hasScheme || hasAuthority {
		path = normalizePath(path)
	}
	u.path = httpxQuote(path, pathSafe)
	if hasQuery {
		q := httpxQuote(query, querySafe)
		u.query = &q
	}
	if hasFrag {
		f := httpxQuote(frag, fragSafe)
		u.fragment = &f
	}
	return u, nil
}

// encodeHost is httpx's encode_host.
func encodeHost(host string) (string, error) {
	switch {
	case host == "":
		return "", nil
	case ipv4Style.MatchString(host):
		if a, err := netip.ParseAddr(host); err != nil || !a.Is4() {
			return "", fmt.Errorf("%w: invalid IPv4 address %q", errInvalidURL, host)
		}
		return host, nil
	case strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && len(host) >= 2:
		if a, err := netip.ParseAddr(host[1 : len(host)-1]); err != nil || !a.Is6() {
			return "", fmt.Errorf("%w: invalid IPv6 address %q", errInvalidURL, host)
		}
		return host[1 : len(host)-1], nil
	case isASCII(host):
		return httpxQuote(strings.ToLower(host), hostSafe), nil
	}
	// idna.encode(host.lower()): IDNA 2008, its labels as they are (no UTS 46 mapping), split at any
	// of the full stops it knows, a trailing one kept
	name := idnaDots.Replace(strings.ToLower(host))
	trailing := strings.HasSuffix(name, ".")
	encoded, err := idnaProfile.ToASCII(strings.TrimSuffix(name, "."))
	if err != nil || name == "." {
		return "", fmt.Errorf("%w: invalid IDNA hostname %q", errInvalidURL, host)
	}
	if trailing {
		encoded += "."
	}
	return encoded, nil
}

var idnaDots = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".")

// idnaProfile checks a label as the idna package's check_label does, as far as x/net/idna can: it
// has no IDNA 2008 code point classes, and lets through a code point UTS 46 keeps but IDNA 2008
// disallows (a symbol such as U+2603), which idna refuses.
var idnaProfile = idna.New(idna.ValidateLabels(true), idna.VerifyDNSLength(true), idna.BidiRule(), idna.CheckJoiners(true), idna.CheckHyphens(true), idna.StrictDomainName(true))

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// normalizePort is httpx's normalize_port: int(port), none for the scheme's default (of the scheme
// as written).
func normalizePort(port string, given bool, scheme string) (int, error) {
	if !given || port == "" {
		return -1, nil
	}
	n, ok := cost.PythonInt(port)
	if !ok || !n.IsInt64() || n.Int64() > 1<<31 || n.Int64() < -(1<<31) {
		return 0, fmt.Errorf("%w: invalid port %q", errInvalidURL, port)
	}
	p := int(n.Int64())
	if def, ok := map[string]int{"ftp": 21, "http": 80, "https": 443, "ws": 80, "wss": 443}[scheme]; ok && p == def {
		return -1, nil
	}
	return p, nil
}

// validatePath is httpx's validate_path.
func validatePath(path string, hasScheme, hasAuthority bool) error {
	if hasAuthority && path != "" && !strings.HasPrefix(path, "/") {
		return fmt.Errorf("%w: for absolute URLs, path must be empty or begin with '/'", errInvalidURL)
	}
	if !hasScheme && !hasAuthority && (strings.HasPrefix(path, "//") || strings.HasPrefix(path, ":")) {
		return fmt.Errorf("%w: relative URL path %q", errInvalidURL, path)
	}
	return nil
}

// normalizePath is httpx's normalize_path: "." and ".." segments dropped.
func normalizePath(path string) string {
	if !strings.Contains(path, ".") {
		return path
	}
	components := strings.Split(path, "/")
	dots := false
	for _, c := range components {
		if c == "." || c == ".." {
			dots = true
		}
	}
	if !dots {
		return path
	}
	var out []string
	for _, c := range components {
		switch c {
		case ".":
		case "..":
			if len(out) > 1 || len(out) == 1 && out[0] != "" {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, c)
		}
	}
	return strings.Join(out, "/")
}

// httpxQuote is httpx's quote: s percent-encoded but its unreserved and safe characters, and the
// %xx escapes it has already.
func httpxQuote(s, safe string) string {
	var b strings.Builder
	last := 0
	for _, m := range percentEscape.FindAllStringIndex(s, -1) {
		percentEncoded(&b, s[last:m[0]], safe)
		b.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	percentEncoded(&b, s[last:], safe)
	return b.String()
}

func percentEncoded(b *strings.Builder, s, safe string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x80 && (strings.IndexByte(unreservedChars, c) >= 0 || strings.IndexByte(safe, c) >= 0) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(b, "%%%02X", c)
		}
	}
}

// netloc is httpx's URL.netloc: the host (in brackets when it has a colon) and the port.
func (u httpxURL) netloc() string {
	h := u.host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if u.port >= 0 {
		h += ":" + strconv.Itoa(u.port)
	}
	return h
}

// authority is httpx's ParseResult.authority.
func (u httpxURL) authority() string {
	if u.userinfo != "" {
		return u.userinfo + "@" + u.netloc()
	}
	return u.netloc()
}

// String is str(url).
func (u httpxURL) String() string {
	var b strings.Builder
	if u.scheme != "" {
		b.WriteString(u.scheme + ":")
	}
	if a := u.authority(); a != "" {
		b.WriteString("//" + a)
	}
	b.WriteString(u.path)
	if u.query != nil {
		b.WriteString("?" + *u.query)
	}
	if u.fragment != nil {
		b.WriteString("#" + *u.fragment)
	}
	return b.String()
}

// rawPath is httpx's URL.raw_path, the request target: the path ("/" for none) and the query.
func (u httpxURL) rawPath() string {
	p := u.path
	if p == "" {
		p = "/"
	}
	if u.query != nil {
		p += "?" + *u.query
	}
	return p
}

// portOrDefault is httpx's _port_or_default.
func (u httpxURL) portOrDefault() int {
	if u.port >= 0 {
		return u.port
	}
	switch u.scheme {
	case "http":
		return 80
	case "https":
		return 443
	}
	return -1
}

// withQuery is the URL with query (nil for none), as copy_with(params=...) makes it.
func (u httpxURL) withQuery(query *string) httpxURL {
	u.query = query
	return u
}

// credentials are httpx's URL.username and URL.password: the user info unquoted.
func (u httpxURL) credentials() (string, string) {
	user, pass, _ := strings.Cut(u.userinfo, ":")
	return pyUnquote(user), pyUnquote(pass)
}

// pyUnquote is urllib.parse.unquote(s): its %xx escapes decoded, as UTF-8 with what is not
// replaced.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var raw []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			raw = append(raw, byte(v))
			i += 2
			continue
		}
		raw = append(raw, s[i])
	}
	return pyDecodeReplace(raw)
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// pyDecodeReplace is bytes.decode("utf-8", "replace"): each maximal invalid subpart one U+FFFD.
func pyDecodeReplace(b []byte) string {
	var out strings.Builder
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			out.WriteRune(r)
			i += size
			continue
		}
		i += invalidSubpart(b[i:])
		out.WriteRune(utf8.RuneError)
	}
	return out.String()
}

// invalidSubpart is how many bytes of b, which does not begin with a character, are its maximal
// subpart: the start of a character's encoding that is not completed.
func invalidSubpart(b []byte) int {
	c := b[0]
	var need int
	lo, hi := byte(0x80), byte(0xbf)
	switch {
	case 0xc2 <= c && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case 0xe1 <= c && c <= 0xec || c == 0xee || c == 0xef:
		need = 2
	case c == 0xed:
		need, hi = 2, 0x9f
	case c == 0xf0:
		need, lo = 3, 0x90
	case 0xf1 <= c && c <= 0xf3:
		need = 3
	case c == 0xf4:
		need, hi = 3, 0x8f
	default:
		return 1
	}
	n := 1
	for k := 0; k < need && n < len(b); k++ {
		if b[n] < lo || b[n] > hi {
			break
		}
		lo, hi = 0x80, 0xbf
		n++
	}
	return n
}

// pyQuotePlus is urllib.parse.quote_plus(s, safe=""): what urlencode writes a query's names and
// values with.
func pyQuotePlus(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-~", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

type queryPair struct{ name, value string }

// pyParseQSL is urllib.parse.parse_qsl(qs, keep_blank_values): its &-separated names and values,
// unquoted with + read as a space.
func pyParseQSL(qs string, keepBlank bool) []queryPair {
	var out []queryPair
	if qs == "" {
		return nil
	}
	for nv := range strings.SplitSeq(qs, "&") {
		if nv == "" {
			continue
		}
		name, value, ok := strings.Cut(nv, "=")
		if !ok && !keepBlank {
			continue
		}
		if value != "" || keepBlank {
			out = append(out, queryPair{
				pyUnquote(strings.ReplaceAll(name, "+", " ")),
				pyUnquote(strings.ReplaceAll(value, "+", " ")),
			})
		}
	}
	return out
}

// getQuery is the query HTTPHandler.get sends url (as join_api_base wrote it) with: the parameters
// of its query with a value (extract_query_params: dict(parse_qsl(urlsplit(url).query)), a name's
// last value at its first place), which httpx's URL(url, params=...) writes in place of the query
// with urlencode; none for no parameters.
func getQuery(url string) *string {
	rawQuery := ""
	if before, _, ok := strings.Cut(url, "#"); ok {
		url = before
	}
	if _, q, ok := strings.Cut(url, "?"); ok {
		rawQuery = q
	}
	var order []string
	values := map[string]string{}
	for _, p := range pyParseQSL(rawQuery, false) {
		if _, ok := values[p.name]; !ok {
			order = append(order, p.name)
		}
		values[p.name] = p.value
	}
	if len(order) == 0 {
		return nil
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, pyQuotePlus(name)+"="+pyQuotePlus(values[name]))
	}
	q := strings.Join(parts, "&")
	return &q
}

