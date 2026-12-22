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

// secretsOf are those of a config, before its os.environ/ references are resolved: every value of the environment
// it refers to, whatever the setting, as a reference may be in the wrong place, and the values of secretName.
func secretsOf(root *yaml.Node) secrets {
	s := secrets{}
	var visit func(n *yaml.Node, secret bool)
	visit = func(n *yaml.Node, secret bool) {
		switch n.Kind {
		case yaml.ScalarNode:
			if name, ok := strings.CutPrefix(n.Value, envPrefix); ok {
				s.add(os.Getenv(name))
			} else if secret {
				s.add(n.Value)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				visit(n.Content[i+1], secret || secretName.MatchString(n.Content[i].Value))
			}
		default:
			for _, c := range n.Content {
				visit(c, secret)
			}
		}
	}
	visit(root, false)
	return s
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
			// where its password ends is not known
			for _, part := range strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune("/@:?&=#", r) }) {
				s.add(part)
			}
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

var (
	// yamlQuotes are the values, whole or cut short, and the names that an error of the YAML library quotes.
	yamlQuotes = regexp.MustCompile("(cannot unmarshal \\S+) `[^`]*`|(unknown anchor) '[^']*'|(mapping key) \"(?:[^\"\\\\]|\\\\.)*\"")
	// urlQuotes is what net/url says of what is no URL: the text, and the part it could not read.
	urlQuotes = regexp.MustCompile(`parse "(?:[^"\\]|\\.)*": .*`)
)

// hide is err without the values of s in its text.
func (s secrets) hide(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	// the longest first: a URL before the password in it
	for _, v := range slices.SortedFunc(maps.Keys(s), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		for _, form := range []string{v, strings.Trim(strconv.Quote(v), `"`), url.QueryEscape(v), url.PathEscape(v)} {
			text = strings.ReplaceAll(text, form, s[v])
		}
	}
	text = yamlQuotes.ReplaceAllString(text, "$1$2$3 "+hidden)
	text = urlQuotes.ReplaceAllString(text, "not a URL")
	if text == err.Error() {
		return err
	}
	return &hiddenError{text: text, err: err}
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
		if name, value, _ := strings.Cut(v, "="); secretName.MatchString(name) {
			all.add(value)
		}
	}
	return all.hide(err)
}
