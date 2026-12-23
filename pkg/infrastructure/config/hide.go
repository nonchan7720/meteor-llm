package config

import (
	"cmp"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// hidden is what an error shows in place of a value.
const hidden = "(hidden)"

// secretName is a setting or a variable whose value is a credential, or can hold one: a URL has a user, and a
// token in its path or its query.
var secretName = regexp.MustCompile(`(?i)key|secret|token|passw|credential|auth|header|url|uri|dsn|endpoint|api_base|brokers|connection`)

// secrets are values that an error must not quote, and what it shows instead.
type secrets map[string]string

// brokersName is a setting or a variable that lists servers by their address, which is no secret.
var brokersName = regexp.MustCompile(`(?i)brokers`)

// address is a host and a port.
var address = regexp.MustCompile(`^(?:[\w.-]+|\[[0-9A-Fa-f:.]+\]):\d{1,5}$`)

// secretsOf are those of a config, before its os.environ/ references are resolved: every value of the environment
// it refers to, whatever the setting, as a reference may be in the wrong place, and the values of secretName.
func secretsOf(root *yaml.Node) secrets {
	s := secrets{}
	var visit func(n *yaml.Node, secret, brokers bool)
	visit = func(n *yaml.Node, secret, brokers bool) {
		switch n.Kind {
		case yaml.ScalarNode:
			v := n.Value
			name, isEnv := strings.CutPrefix(v, envPrefix)
			if isEnv {
				v = os.Getenv(name)
			}
			switch {
			case brokers:
				s.addBrokers(v)
			case isEnv || secret:
				s.add(v)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				name := n.Content[i].Value
				visit(n.Content[i+1], secret || secretName.MatchString(name), brokersName.MatchString(name) || brokers && !secretName.MatchString(name))
			}
		default:
			for _, c := range n.Content {
				visit(c, secret, brokers)
			}
		}
	}
	visit(root, false, false)
	return s
}

// addBrokers adds what the list v of servers holds besides their addresses.
func (s secrets) addBrokers(v string) {
	for item := range strings.SplitSeq(v, ",") {
		item = strings.TrimSpace(item)
		at := strings.LastIndex(item, "@")
		switch {
		case address.MatchString(item):
		case !strings.Contains(item, "://") && at >= 0 && address.MatchString(item[at+1:]):
			_, password, _ := strings.Cut(item[:at], ":")
			s.add(password)
			s[item] = hidden + item[at:]
		default:
			s.add(item)
		}
	}
}

// add adds v and the parts of it that an error may quote alone: the items of a list, the values of its pairs
// (a list of headers), and what a URL holds besides its host.
func (s secrets) add(v string) {
	v = strings.TrimSpace(v)
	if _, isFlag := llm.ParseFlag(v); isFlag || len(v) < 4 || s[v] != "" {
		// "true" or "5" is no secret, and hiding it would leave an error unreadable
		return
	}
	s[v] = hidden
	if scheme, rest, isURL := strings.Cut(v, "://"); isURL {
		u, err := url.Parse(v)
		if err != nil {
			s.addUnread(rest)
			return
		}
		s[v] = scheme + "://" + cmp.Or(u.Host, hidden)
		if u.User != nil || u.RawQuery != "" || strings.Trim(u.Path, "/") != "" {
			s[v] += "/" + hidden
		}
		password, _ := u.User.Password()
		s.add(password)
		for _, values := range u.Query() {
			for _, value := range values {
				s.add(value)
			}
		}
		return
	}
	for item := range strings.SplitSeq(v, ",") {
		s.add(item)
		if _, value, isPair := strings.Cut(item, "="); isPair {
			s.add(value)
		}
	}
}

// addUnread adds what may be secret of rest, a URL that cannot be read, after its scheme: where its password ends is
// not known, so all that follows the user is, and the parts of it. The user and the host are none.
func (s secrets) addUnread(rest string) {
	end := strings.LastIndex(rest, "@")
	if end >= 0 {
		if _, password, ok := strings.Cut(rest[:end], ":"); ok {
			s.add(password)
			s.addParts(password)
		}
		rest = rest[end+1:]
	}
	host := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host = rest[:i]
		s.addParts(rest[i:])
	}
	if _, port, ok := strings.Cut(host, ":"); ok && strings.Trim(port, "0123456789") != "" {
		// the password of a URL without its "@"
		s.add(port)
	}
}

// addParts adds the parts of a URL that an error may quote alone, but for the names of its query's values.
func (s secrets) addParts(v string) {
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune("/@:?&#", r) }) {
		if _, value, isPair := strings.Cut(part, "="); isPair {
			part = value
		}
		s.add(part)
	}
}

var (
	// yamlQuotes are the values, whole or cut short, and the names that an error of the YAML library quotes. A value
	// may have a backtick itself: one that cannot be unmarshaled is cut to 10 bytes, and one that cannot be decoded
	// is the whole error.
	yamlQuotes = regexp.MustCompile("(cannot unmarshal(?: !![a-z]+)?)(?: ![^ `\\n]*)? `(?s:.{0,10})` into |(cannot decode) (?s:.*)` as a |" +
		"(unknown anchor|anchor) '[^']*'|(mapping key) \"(?:[^\"\\\\]|\\\\.)*\"|(invalid map key:) (?s:.*)")
	// urlQuotes is what net/url says of what is no URL: the text, and the part it could not read.
	urlQuotes = regexp.MustCompile(`parse "(?:[^"\\]|\\.)*": .*`)
)

// hide is err without the values of s in its text.
func (s secrets) hide(err error) error {
	if err == nil {
		return nil
	}
	// before the values, one of which may be a part of what is quoted
	text := yamlQuotes.ReplaceAllStringFunc(err.Error(), hideQuote)
	// the longest first: a URL before the password in it
	for _, v := range slices.SortedFunc(maps.Keys(s), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		for _, form := range []string{v, strings.Trim(strconv.Quote(v), `"`), url.QueryEscape(v), url.PathEscape(v)} {
			text = strings.ReplaceAll(text, form, s[v])
		}
	}
	text = urlQuotes.ReplaceAllString(text, "not a URL")
	if text == err.Error() {
		return err
	}
	return &hiddenError{text: text, err: err}
}

// hideQuote is quote, a match of yamlQuotes, without what it quotes.
func hideQuote(quote string) string {
	m := yamlQuotes.FindStringSubmatch(quote)
	// how it goes on: " into int", " as a !!int"
	var end string
	for _, s := range []string{" into ", " as a "} {
		if strings.HasSuffix(quote, "`"+s) {
			end = s
		}
	}
	return cmp.Or(m[1:]...) + " " + hidden + end
}

// hiddenError is an error whose own text quotes a secret.
type hiddenError struct {
	text string
	err  error
}

func (e *hiddenError) Error() string { return e.text }

func (e *hiddenError) Unwrap() error { return e.err }

// HideSecrets is err, of the start of a server with c, without the credentials it quotes: those of the config and
// those the environment gives by itself.
func (c *Config) HideSecrets(err error) error {
	all := maps.Clone(c.secrets)
	if all == nil {
		all = secrets{}
	}
	for _, v := range os.Environ() {
		if name, value, _ := strings.Cut(v, "="); brokersName.MatchString(name) {
			all.addBrokers(value)
		} else if secretName.MatchString(name) {
			all.add(value)
		}
	}
	return all.hide(err)
}
