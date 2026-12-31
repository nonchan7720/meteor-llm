package config

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// hidden is what an error shows in place of a value.
const hidden = "(hidden)"

// secretName is a setting or a variable whose value is a credential, or can hold one: a URL has a user, and a
// token in its path or its query.
var secretName = regexp.MustCompile(`(?i)key|secret|token|passw|credential|auth|header|url|uri|dsn|endpoint|api_base|brokers|connection`)

// nameSetting is a setting whose value is a name to read, not one that a key may stand in by mistake.
var nameSetting = regexp.MustCompile(`(?i)host|name$`)

// secrets are values that an error must not quote.
type secrets struct {
	// values are hidden wherever they stand, with what is shown instead
	values map[string]string
	// words are hidden where they stand alone: a part of a URL's path may be a common word
	words map[string]bool
}

func noSecrets() secrets { return secrets{values: map[string]string{}, words: map[string]bool{}} }

// brokersName is a setting or a variable that lists servers by their address, which is no secret.
var brokersName = regexp.MustCompile(`(?i)brokers`)

// address is a host and a port.
var address = regexp.MustCompile(`^(?:[\w.-]+|\[[0-9A-Fa-f:.]+\]):\d{1,5}$`)

// secretsOf are those of a config, before its os.environ/ references are resolved: every value of the environment
// it refers to, whatever the setting, as a reference may be in the wrong place, and the values of secretName.
//
// A key in a setting of another kind, or in place of a setting's name, is known by its look (keyLike) only.
func secretsOf(root *yaml.Node) secrets {
	s := noSecrets()
	type visited struct {
		n                     *yaml.Node
		secret, brokers, name bool
	}
	seen := map[visited]bool{}
	var visit func(n *yaml.Node, secret, brokers, isName bool)
	visit = func(n *yaml.Node, secret, brokers, isName bool) {
		// an alias may be in what it stands for, or stand for many others
		if at := (visited{n, secret, brokers, isName}); seen[at] {
			return
		} else {
			seen[at] = true
		}
		switch n.Kind {
		case yaml.AliasNode:
			visit(n.Alias, secret, brokers, isName)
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
			case !isName:
				s.addKeys(v)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				key := n.Content[i]
				if key.Kind == yaml.AliasNode {
					key = key.Alias
				}
				name := key.Value
				s.addKeys(name)
				visit(n.Content[i+1], secret || secretName.MatchString(name), brokersName.MatchString(name) || brokers && !secretName.MatchString(name),
					nameSetting.MatchString(name))
			}
		default:
			for _, c := range n.Content {
				visit(c, secret, brokers, isName)
			}
		}
	}
	visit(root, false, false, false)
	return s
}

// addKeys adds the words of v that look like a key.
func (s secrets) addKeys(v string) {
	for _, word := range words(v) {
		if keyLike(word) {
			s.words[word] = true
		}
	}
}

// words are the runs of letters and digits of v.
func words(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// keyLike reports whether word, one of letters and digits, looks like one of a key and not of a name: letters and digits
// mixed, or, when it is long, both cases.
func keyLike(word string) bool {
	has := func(is func(rune) bool) bool { return strings.ContainsFunc(word, is) }
	return len(word) >= 8 && has(unicode.IsLetter) && has(unicode.IsDigit) || len(word) >= 16 && has(unicode.IsUpper) && has(unicode.IsLower)
}

// variableName is the form of the name of an environment variable.
var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// unset is the error of a reference to the variable name, which is not set: a key may have been written in its place.
func unset(line int, name string) error {
	if !variableName.MatchString(name) || slices.ContainsFunc(words(name), keyLike) {
		return fmt.Errorf("line %d: what follows %s is no name of an environment variable, or looks like a key", line, envPrefix)
	}
	return fmt.Errorf("line %d: environment variable %s is not set", line, name)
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
			s.values[item] = hidden + item[at:]
		default:
			s.add(item)
		}
	}
}

// add adds v and the parts of it that an error may quote alone: the items of a list, the values of its pairs
// (a list of headers), and what a URL holds besides its host.
func (s secrets) add(v string) {
	v = strings.TrimSpace(v)
	if _, isFlag := llm.ParseFlag(v); isFlag || len(v) < 4 || s.values[v] != "" {
		// "true" or "5" is no secret, and hiding it would leave an error unreadable
		return
	}
	s.values[v] = hidden
	if scheme, rest, isURL := strings.Cut(v, "://"); isURL {
		u, err := url.Parse(v)
		if err != nil {
			s.addUnread(rest)
			return
		}
		authority, after := rest, ""
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			authority, after = rest[:i], rest[i:]
		}
		if strings.Contains(after, "@") {
			// that may be the end of the user info, whose password has a /, a ? or a # that is not encoded, and all
			// before it a part of the password: redis://user:12/3@host
			s.addUnread(rest)
		} else {
			s.values[v] = scheme + "://" + cmp.Or(u.Host, hidden)
			if len(authority) > len(u.Host) || strings.Trim(after, "/") != "" {
				s.values[v] += "/" + hidden
			}
		}
		s.addWords(after)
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

// addWords adds the parts of after, what follows the host of a URL that can be read, as words.
func (s secrets) addWords(after string) {
	s.addKeys(after)
	if plain, err := url.PathUnescape(after); err == nil {
		after += "/" + plain
	}
	for _, part := range urlParts(after) {
		if _, isFlag := llm.ParseFlag(part); !isFlag && len(part) >= 4 {
			s.words[part] = true
		}
	}
}

// addParts adds the parts of a URL that an error may quote alone, but for the names of its query's values.
func (s secrets) addParts(v string) {
	for _, part := range urlParts(v) {
		s.add(part)
	}
}

func urlParts(v string) []string {
	parts := strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune("/@:?&#", r) })
	for i, part := range parts {
		if _, value, isPair := strings.Cut(part, "="); isPair {
			parts[i] = value
		}
	}
	return parts
}

var (
	// yamlQuotes are the values, whole or cut short, and the names that an error of the YAML library quotes. A value
	// may have a backtick itself: one that cannot be unmarshaled is cut to 10 bytes, and one that cannot be decoded
	// is the whole error.
	yamlQuotes = regexp.MustCompile("(cannot unmarshal(?: !![a-z]+)?)(?: ![^ `\\n]*)? `(?s:.{0,10})` into |(cannot decode) (?s:.*)` as a |" +
		"(field) (?s:.*?) not found in type |(unknown anchor|anchor) '[^']*'|(mapping key) \"(?:[^\"\\\\]|\\\\.)*\"|(invalid map key:) (?s:.*)")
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
	for _, v := range longestFirst(s.values) {
		for _, form := range []string{v, strings.Trim(strconv.Quote(v), `"`), url.QueryEscape(v), url.PathEscape(v)} {
			text = strings.ReplaceAll(text, form, s.values[v])
		}
	}
	for _, v := range longestFirst(s.words) {
		text = hideWord(text, v)
	}
	text = urlQuotes.ReplaceAllString(text, "not a URL")
	if text == err.Error() {
		return err
	}
	return &hiddenError{text: text, err: err}
}

func longestFirst[V any](m map[string]V) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
}

// hideWord is text without word where no letter, digit or _ stands beside it.
func hideWord(text, word string) string {
	inWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	var out strings.Builder
	for rest, last := text, rune(0); ; {
		i := strings.Index(rest, word)
		if i < 0 {
			out.WriteString(rest)
			return out.String()
		}
		if i > 0 {
			last, _ = utf8.DecodeLastRuneInString(rest[:i])
		}
		next, _ := utf8.DecodeRuneInString(rest[i+len(word):])
		out.WriteString(rest[:i])
		if inWord(last) || inWord(next) {
			out.WriteString(word)
		} else {
			out.WriteString(hidden)
		}
		last, _ = utf8.DecodeLastRuneInString(word)
		rest = rest[i+len(word):]
	}
}

// hideQuote is quote, a match of yamlQuotes, without what it quotes.
func hideQuote(quote string) string {
	m := yamlQuotes.FindStringSubmatch(quote)
	// how it goes on: " into int", " as a !!int", " not found in type config.Config"
	var end string
	for _, s := range []string{" into ", " as a "} {
		if strings.HasSuffix(quote, "`"+s) {
			end = s
		}
	}
	if m[3] != "" {
		end = " not found in type "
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
	all := noSecrets()
	maps.Copy(all.values, c.secrets.values)
	maps.Copy(all.words, c.secrets.words)
	for _, v := range os.Environ() {
		if name, value, _ := strings.Cut(v, "="); brokersName.MatchString(name) {
			all.addBrokers(value)
		} else if secretName.MatchString(name) {
			all.add(value)
		}
	}
	return all.hide(err)
}
