package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// TestSetHeader: get_custom_headers leaves out a header without a value and one Latin-1 cannot encode.
func TestSetHeader(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"gpt":  "gpt",
		"":     "",
		"None": "",
		"café": "caf\xe9",
		"モデル":  "",
	} {
		h := http.Header{}
		setHeader(h, "x-litellm-model-group", value)
		if got := h.Get("x-litellm-model-group"); got != want {
			t.Errorf("%q is sent as %q, want %q", value, got, want)
		}
	}
}

// TestReportedAPIBase: the api base LiteLLM names (get_api_base, _reported_api_base).
func TestReportedAPIBase(t *testing.T) {
	t.Parallel()
	const runtime = "https://bedrock-runtime.us-east-1.amazonaws.com"
	for name, tt := range map[string]struct {
		d         llm.Deployment
		url, want string
	}{
		"configured":              {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "https://a.example/v1?k=1"}, "https://a.example/v1/messages", "https://a.example/v1"},
		"with a password":         {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "https://user:p@ss@a.example:8443/v1/@x?k=1"}, "https://a.example/v1/messages", "https://a.example:8443/v1/@x"},
		"a password, no scheme":   {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "user:pass@a.example"}, "", "a.example"},
		"openai's own":            {llm.Deployment{Provider: llm.ProviderOpenAI}, "https://api.openai.com/v1/responses", "https://api.openai.com"},
		"from the environment":    {llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: "https://env.example"}, "https://env.example/v1/messages", ""},
		"bedrock, not configured": {llm.Deployment{Provider: llm.ProviderBedrock}, runtime + "/model/m/converse", ""},
		"bedrock, another host":   {llm.Deployment{Provider: llm.ProviderBedrock, ConfiguredAPIBase: "https://b.example"}, runtime + "/model/m/converse", runtime},
	} {
		if got := reportedAPIBase(answer{deployment: tt.d, url: tt.url}); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

// TestTakeCallID: the client's id is the call's when LiteLLM takes it, in a trace that is not named
// by it.
func TestTakeCallID(t *testing.T) {
	for _, tt := range []struct{ name, given, want, header string }{
		{"given", "my-call", "my-call", "my-call"},
		{"longest", strings.Repeat("a", 256), strings.Repeat("a", 256), strings.Repeat("a", 256)},
		{"latin-1", "caf\xe9", "café", "caf\xe9"},
		// a UTF-8 é is two Latin-1 characters
		{"utf-8", "é", "Ã©", "é"},
		{"empty", "", "", ""},
		{"too long", strings.Repeat("a", 257), "", ""},
	} {
		in := http.Header{"X-Litellm-Call-Id": {tt.given}}
		c := (&Proxy{}).newCall(CallInput{Header: in})
		out := http.Header{}
		c.takeCallID(out)
		got := out.Get("x-litellm-call-id")
		if tt.want == "" {
			if len(c.req.CallID) != 36 || got != c.req.CallID || c.traceID() != c.req.CallID {
				t.Errorf("%s: id %q, header %q, trace %q", tt.name, c.req.CallID, got, c.traceID())
			}
			continue
		}
		if c.req.CallID != tt.want || got != tt.header || len(c.traceID()) != 36 {
			t.Errorf("%s: id %q, header %q, trace %q", tt.name, c.req.CallID, got, c.traceID())
		}
	}
	// a credential is answered, but names neither the call nor its trace
	const key = "sk-proj-0123456789abcdef"
	c := (&Proxy{}).newCall(CallInput{Header: http.Header{"X-Litellm-Call-Id": {key}}})
	out := http.Header{}
	c.takeCallID(out)
	if len(c.req.CallID) != 36 || len(c.traceID()) != 36 || out.Get("x-litellm-call-id") != key {
		t.Errorf("credential: id %q, header %q, trace %q", c.req.CallID, out.Get("x-litellm-call-id"), c.traceID())
	}
}

func TestSafeURL(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"": "",
		"https://a.example/openai/responses?api-version=preview": "https://a.example/openai/responses?api-version=preview",
		"https://user:p@ss@a.example/v1/@x":                      "https://a.example/v1/@x",
		"https://a.example/v1?key=abcdefghijkl":                  "https://a.example/v1?key=*****ijkl",
		"https://a.example/v1?api_key=abcdefghij&b=12":           "https://a.example/v1?api_key=*****b=12",
		"https://a.example/v1?key=abcde":                         "https://a.example/v1?key=*****",
		"https://a.example/v1?sv=1&sig=abc%2F&x_auth_token=t&n":  "https://a.example/v1?sv=1&sig=*****&x_auth_token=*****&n",
		"https://a.example/v1?api_key=abcdefghij&sig=secret":     "https://a.example/v1?api_key=*********",
		// a password that is not escaped
		"https://user:hun/ter2@a.example/v1":            "https://a.example/v1",
		"https://user:hun#ter2@a.example/v1":            "https://a.example/v1",
		"https://user:hun?ter2@a.example/v1":            "https://a.example/v1",
		"https://a.example:8443/v1/@x?b=c@d":            "https://a.example:8443/v1/@x?b=c@d",
		"http://[::1]:80/v1/@x":                         "http://[::1]:80/v1/@x",
		"https://a.example/v1?accessToken=t&pwd=p&b=1":  "https://a.example/v1?accessToken=*****&pwd=*****&b=1",
		"https://a.example/v1?x=1;token=t&credentials=": "https://a.example/v1?x=1;token=*****&credentials=",
		"https://a.example/v1?api_key2=t&%74oken=t":     "https://a.example/v1?api_key2=*****&%74oken=*****",
		"https://a.example/v1;token=t/x?b=1#token=t":    "https://a.example/v1;token=*****/x?b=1#*****",
	} {
		if got := llm.SafeURL(raw); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
}

func TestSafeURLError(t *testing.T) {
	t.Parallel()
	err := llm.SafeURLError(fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: "http://u:p@a.example/v1?token=t", Err: errors.New("refused")}))
	if want := `send: Post "http://a.example/v1?token=*****": refused`; err.Error() != want {
		t.Errorf("%v, want %s", err, want)
	}
}
