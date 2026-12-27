package redact_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redact"
)

func TestURL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                                      "",
		"https://logs.example/in":               "https://logs.example/in",
		"https://logs.example:8443/in/a@b":      "https://logs.example:8443/in/a@b",
		"https://u:p@logs.example/in":           "https://REDACTED@logs.example/in",
		"https://token@logs.example":            "https://REDACTED@logs.example",
		"https://u:p@w@logs.example":            "https://REDACTED@logs.example",
		"https://logs.example/in?a=1&b=x=y&c&":  "https://logs.example/in?a=REDACTED&b=REDACTED&REDACTED&",
		"https://logs.example/in?a=1;token=k#f": "https://logs.example/in?a=REDACTED#REDACTED",
		"u:p@collector:4317":                    "REDACTED@collector:4317",
		"https://logs.example/v1;a=k;b/c;d=e?f": "https://logs.example/v1;a=REDACTED;b/c;d=REDACTED?REDACTED",
		"https:/u:p@logs.example/v1":            "(the endpoint is not a valid URL)",
		"https:///u:p@logs.example/v1":          "(the endpoint is not a valid URL)",
		"///u:p@collector:4317":                 "(the endpoint is not a valid URL)",
		"/u:p@collector:4317":                   "(the endpoint is not a valid URL)",
		"custom:///u:p@collector:4317":          "(the endpoint is not a valid URL)",
		"custom://authority/u:p@collector:4317": "(the endpoint is not a valid URL)",
		"https://u:p/w@logs.example":            "(the endpoint is not a valid URL)",
		"https://u:p%zz@logs.example":           "(the endpoint is not a valid URL)",
	} {
		if got := redact.New(in).URL(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestText(t *testing.T) {
	t.Parallel()
	e := redact.New(`https://name:pa%2Fss@logs.example/in?token=a%26bcd&v=1&bare`, "Bearer abcdef", `quo"ted`, "")
	for in, want := range map[string]string{
		"status 401 at 10:01": "status 401 at 10:01",
		`Post "https://name:xxxxx@logs.example/in?token=a%26bcd&v=1": dial tcp: refused`: `Post "https://REDACTED@logs.example/in?token=REDACTED&v=REDACTED": dial tcp: refused`,
		`Get "https://other.example/x?q=a\"b c": EOF`:                                    `Get "https://other.example/x?q=REDACTED": EOF`,
		"see https://other.example/x?sig=zz, or not":                                     "see https://other.example/x?sig=REDACTED or not",
		"no a&bcd or a%26bcd, bare":                                                      "no REDACTED or REDACTED, REDACTED",
		`{"token":"a\u0026bcd","k":"quo\"ted"}`:                                          `{"token":"REDACTED","k":"REDACTED"}`,
		"pa/ss pa%2Fss name":                                                             "REDACTED REDACTED REDACTED",
		"Basic bmFtZTpwYS9zcw==, abcdef":                                                 "Basic REDACTED, REDACTED",
	} {
		if got := e.Text(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// An error about an endpoint that cannot be parsed quotes any part of it.
func TestError(t *testing.T) {
	t.Parallel()
	if got := redact.New("https://u:p/w@h").Error(errors.New(`invalid port ":p"`)); got.Error() != "the endpoint is not a valid URL" {
		t.Error(got)
	}
	e := redact.New("https://h?k=secret")
	cause := errors.New("secret")
	if got := e.Error(cause); got.Error() != "REDACTED" || errors.Is(got, cause) {
		t.Error(got)
	}
	if e.Error(nil) != nil {
		t.Error("an error of none")
	}
}

// A credential at the end of what is shown is not cut to an unrecognized part.
func TestAnswer(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 1020) + "a-long-secret" + strings.Repeat("y", 1<<20)
	if got := redact.New("https://h?k=a-long-secret").Answer(strings.NewReader(body)); got != strings.Repeat("x", 1020)+"REDA" {
		t.Errorf("%d: %s", len(got), got[1000:])
	}
	// what is read ends within a credential, and masking the ones before it makes the text short
	long := strings.Repeat("0123456789abcdef", 250)
	got := redact.New("https://h?k=" + long).Answer(strings.NewReader(strings.Repeat(long, 20)))
	if strings.Contains(got, "0123") || !strings.HasPrefix(got, "REDACTED") {
		t.Error(got)
	}
	got = redact.New("https://h").Answer(strings.NewReader(strings.Repeat(" ", 1<<16-20) + "https://u:pass-word-and-more@h"))
	if strings.Contains(got, "u:pass") {
		t.Error(got)
	}
}

// A gRPC target may name its resolver, with an authority or without: a user info before its host is a
// credential too, also where an error quotes the address alone.
func TestResolverTargets(t *testing.T) {
	t.Parallel()
	for target, shown := range map[string]string{
		"passthrough:///url-user:url-pass@h:4317":          "passthrough:///REDACTED@h:4317",
		"passthrough:url-user:url-pass@h:4317":             "passthrough:REDACTED@h:4317",
		"dns://10.0.0.1/url-user:url-pass@h:4317":          "dns://10.0.0.1/REDACTED@h:4317",
		"dns:///url-user:url-pass@h:4317?token=url-token1": "dns:///REDACTED@h:4317?token=REDACTED",
		"unix://url-user:url-pass@h/x":                     "unix://REDACTED@h/x",
		"url-user:url-pass@h:4317":                         "REDACTED@h:4317",
		"passthrough:///h:4317":                            "passthrough:///h:4317",
		"http://h/a@b":                                     "http://h/a@b",
	} {
		e := redact.New(target)
		if e.URL() != shown {
			t.Errorf("%s is shown as %s, want %s", target, e.URL(), shown)
		}
		if got := e.Text("dial tcp: address url-user:url-pass@h:4317, user url-user, password url-pass"); strings.Contains(target, "url-pass") &&
			(strings.Contains(got, "url-user") || strings.Contains(got, "url-pass")) {
			t.Errorf("%s: %s", target, got)
		}
	}
}

// What a header is made of is found too: it is sent without the space around it, and an answer may name
// a part of it.
func TestParts(t *testing.T) {
	t.Parallel()
	for value, secret := range map[string]string{
		" header-key ":                     "header-key",
		" Bearer  abcdef ":                 "abcdef",
		"Basic dXNlcjE6aHVudGVyMg==":       "hunter2",
		"theme=dark; session=abcdef; a=b":  "abcdef",
		`Token token="abcdef", id="12345"`: "abcdef",
	} {
		if got := redact.New("https://h", value).Text("no " + secret + "."); got != "no REDACTED." {
			t.Errorf("%q: %s", value, got)
		}
	}
	headers := redact.Headers(map[string]string{
		"X-Key": "abcdef", "content-type": "application/json", "Authorization: Bearer xyz123": "=",
	})
	e := redact.New("https://h", headers...)
	if got := e.Text(`application/json abcdef: invalid header field name "Authorization: Bearer xyz123"`); got != `application/json REDACTED: invalid header field name "REDACTED"` {
		t.Error(got)
	}
}

// A value that is a URL is masked whole, also where the URL alone would keep its path.
func TestURLAsValue(t *testing.T) {
	t.Parallel()
	const hook = "https://hooks.example/T000/B000/hook-token"
	if got := redact.New("https://h", hook).Text(`no such hook: "` + hook + `", ` + hook); got != `no such hook: "REDACTED", REDACTED` {
		t.Error(got)
	}
}

// A redirect may name its target without the host, or an answer escape it.
func TestReferences(t *testing.T) {
	t.Parallel()
	e := redact.New("https://h")
	for in, want := range map[string]string{
		`Get "/login?sig=abc": stopped after 10 redirects`: `Get "/login?sig=REDACTED": stopped after 10 redirects`,
		`Get "/login?a b": stopped after 10 redirects`:     `Get "/login?REDACTED": stopped after 10 redirects`,
		`Post "login?abc": stopped after 10 redirects`:     `Post "login?REDACTED": stopped after 10 redirects`,
		`Get "/login;jwt=abc#def": EOF`:                    `Get "/login;jwt=REDACTED#REDACTED": EOF`,
		`Get "//u:pass@h/login?sig=abc": EOF`:              `Get "//REDACTED@h/login?sig=REDACTED": EOF`,
		`Get "x": failed to parse Location header "/%zz?sig=abc": parse "/%zz?sig=abc": invalid URL escape "%zz"`:       `Get "x": failed to parse Location header "/%zz?sig=REDACTED": (not a valid URL)`,
		`failed to parse Location header "https://u:pa/ss@h": parse "https://u:pa/ss@h": invalid port ":pa" after host`: `failed to parse Location header "(not a valid URL)": (not a valid URL)`,
		`Get "https:/u:pass@h": http: no Host in request URL`:                                                           `Get "(not a valid URL)": http: no Host in request URL`,
		`Get "https://h/@b": EOF, see https://u:pa/ss@h`:                                                                `Get "https://h/@b": EOF, see (not a valid URL)`,
		`<a href='/login?sig=abc&amp;x=def'>`:                                                                           `<a href='/login?sig=REDACTED&amp;x=REDACTED'>`,
		`{"next":"\/login?sig=abc","ok":"yes"}`:                                                                         `{"next":"\/login?sig=REDACTED","ok":"yes"}`,
		`{"next":"https:\/\/u:pass@h\/login?sig=abc","ok":"yes"}`:                                                       `{"next":"https:\/\/REDACTED@h\/login?sig=REDACTED","ok":"yes"}`,
		`see //u:pass@h/x or /cb#access_token=abc`:                                                                      `see //REDACTED@h/x or /cb#REDACTED`,
		`really? "a: b" is "no"; mail to "a@b.example" # 1`:                                                             `really? "a: b" is "no"; mail to "a@b.example" # 1`,
	} {
		if got := e.Text(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

// An answer that ends too early may end within a credential, however it is written.
func TestCutAnswer(t *testing.T) {
	t.Parallel()
	e := redact.New("https://h", "ab/cd=efgh")
	for body, want := range map[string]string{
		"key ab/cd=e": "key ", "key a": "key ", `key ab\/c`: "key ", `key ab\`: "key ", "key ab%2": "key ", "key ab%2Fcd%3": "key ",
		`key ab\u00`: "key ", "key ab&#x2": "key ", "key ab/cd=efgh": "key REDACTED", "key xy": "key xy",
		"see https://u:pas": "see ", `{"to":"https:\/\/u:pas`: `{"to":"`, "see /login?sig=ab": "see /login?sig=REDACTED",
	} {
		broken := io.MultiReader(strings.NewReader(body), iotest.ErrReader(io.ErrUnexpectedEOF))
		if got := e.Answer(broken); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	// the endpoint may cut what it quotes itself; a letter or two are no credential
	for body, want := range map[string]string{"key ab/cd": "key REDACTED", "a lab": "a lab"} {
		if got := e.Answer(strings.NewReader(body)); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}
