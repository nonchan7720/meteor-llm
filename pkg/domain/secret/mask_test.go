package secret_test

import (
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/secret"
)

// A value is found however a text writes it.
func TestMask(t *testing.T) {
	t.Parallel()
	const value = `aB3/x+y="z\q&é ~k==`
	quoted, _ := json.Marshal(value)
	twice, _ := json.Marshal(string(quoted))
	slashes := strings.ReplaceAll(string(quoted), "/", `\/`)
	upper := url.QueryEscape(value)
	hex := regexp.MustCompile(`%..`)
	lower := hex.ReplaceAllStringFunc(upper, strings.ToLower)
	unicode := strings.NewReplacer("/", `\u002f`, "+", `\u002B`, "=", `\u003d`, "é", `\u00e9`).Replace(string(quoted))
	for name, text := range map[string]string{
		"plain": value, "Go": strconv.Quote(value), "Go, ASCII": strconv.QuoteToASCII(value),
		"JSON": string(quoted), "JSON in JSON": string(twice), "JSON with \\/": slashes,
		"JSON with \\/ in JSON": strings.ReplaceAll(slashes, `\`, `\\`),
		"JSON with \\u":         unicode, "JSON with \\u in JSON": strings.ReplaceAll(unicode, `\`, `\\`),
		"a query": upper, "a query, lower case": lower, "a path": url.PathEscape(value),
		"a query in a query": url.QueryEscape(upper), "a query, lower case, in a query": hex.ReplaceAllStringFunc(url.QueryEscape(lower), strings.ToLower),
		"HTML": html.EscapeString(value), "HTML with references": strings.NewReplacer("/", "&#x2F;", "+", "&#43;", "=", "&#61;", "&", "&amp;", `"`, "&quot;").Replace(value),
	} {
		got := secret.Mask("key "+text+" is wrong", []string{value}, false)
		if !strings.HasPrefix(got, "key ") || !strings.HasSuffix(got, " is wrong") || !strings.Contains(got, "REDACTED") ||
			strings.Contains(got, "aB3") || strings.Contains(got, "k=") || strings.Contains(got, "q") {
			t.Errorf("%s: %s gives %s", name, text, got)
		}
	}
}

// A secret may hold what reads as an escape itself.
func TestMaskEscapedSecret(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"ab%2Fcd%2B", "ab%2fcd%2b", `ab\u002fcd+`, "ab&amp;cd", `a\\b\n`, "%25%25"} {
		if got := secret.Mask("a "+value+" b", []string{value}, false); got != "a REDACTED b" {
			t.Errorf("%s: %s", value, got)
		}
	}
}

func TestMaskSeveral(t *testing.T) {
	t.Parallel()
	// overlapping, one within another, side by side, none
	if got := secret.Mask("abcdefghi abcdefg wxyzwxyz abcde.", []string{"abcdef", "", "defghi", "abcdefg", "wxyz"}, false); got != "REDACTED REDACTED REDACTEDREDACTED abcde." {
		t.Error(got)
	}
}

// A text that ends too early may end within a secret, however it is written.
func TestMaskCut(t *testing.T) {
	t.Parallel()
	secrets := []string{"ab/cd=efgh", "xyz123"}
	for text, want := range map[string]string{
		"key ab/cd=e": "key ", "key a": "key ", `key ab\/c`: "key ", `key ab\`: "key ", "key ab%2": "key ", "key ab%2Fcd%3": "key ",
		`key ab\u00`: "key ", "key ab&#x2": "key ", "key ab/cd=efgh": "key REDACTED", "key yz": "key yz", "": "",
	} {
		if got := secret.Mask(text, secrets, true); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
	// whoever wrote a whole text may have cut what it quotes; a letter or two are no secret
	for text, want := range map[string]string{"key ab/cd": "key REDACTED", "a lab": "a lab", "ab/cd is": "ab/cd is"} {
		if got := secret.Mask(text, secrets, false); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

// Every nesting of escapes of the same kind, and a URL's within JSON.
func TestMaskNested(t *testing.T) {
	t.Parallel()
	const value = `x1/+=%\&"é u25;#`
	inJSON := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b[1 : len(b)-1])
	}
	for _, inURL := range []func(string) string{url.QueryEscape, url.PathEscape} {
		text := value
		for range 3 {
			for _, text := range []string{text, inJSON(text), inJSON(inJSON(text)), html.EscapeString(text)} {
				if got := secret.Mask("<"+text+">", []string{value}, false); got != "<REDACTED>" {
					t.Errorf("%s: %s", text, got)
				}
			}
			text = inURL(text)
		}
	}
}
