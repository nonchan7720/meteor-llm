package redirect_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/redirect"
)

func request(t *testing.T, url string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, url, nil)
	for _, k := range []string{"Authorization", "DD-API-KEY", "X-Team", "Referer", "Content-Type", "Content-Encoding"} {
		r.Header.Set(k, "v")
	}
	return r
}

// The headers stay with the origin they are configured for, from the first hop to the last.
func TestWithoutHeaders(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		chain []string
		keeps bool
	}{
		"same origin":         {[]string{"https://a.example/x", "https://a.example/y"}, true},
		"default port":        {[]string{"https://a.example/x", "https://A.example:443/y"}, true},
		"to https":            {[]string{"http://a.example/x", "https://a.example/x"}, true},
		"to https, own port":  {[]string{"http://a.example:8080/x", "https://a.example/x"}, false},
		"to http":             {[]string{"https://a.example/x", "http://a.example/x"}, false},
		"to https and back":   {[]string{"http://a.example/x", "https://a.example/x", "http://a.example/x"}, false},
		"another host":        {[]string{"https://a.example/x", "https://b.example/x"}, false},
		"a subdomain":         {[]string{"https://a.example/x", "https://b.a.example/x"}, false},
		"another port":        {[]string{"https://a.example/x", "https://a.example:8443/x"}, false},
		"another host, twice": {[]string{"https://a.example/x", "https://b.example/x", "https://b.example/y"}, false},
		"back again":          {[]string{"https://a.example/x", "https://b.example/x", "https://a.example/x"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var via []*http.Request
			for _, u := range c.chain {
				via = append(via, request(t, u))
			}
			req := via[len(via)-1]
			if err := redirect.WithoutHeaders(req, via[:len(via)-1]); err != nil {
				t.Fatal(err)
			}
			want := []string{"Content-Encoding", "Content-Type"}
			if c.keeps {
				want = []string{"Authorization", "Content-Encoding", "Content-Type", "Dd-Api-Key", "Referer", "X-Team"}
			}
			var got []string
			for k := range req.Header {
				got = append(got, k)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("headers %v, want %v", got, want)
			}
		})
	}
}

func TestEndlessRedirects(t *testing.T) {
	t.Parallel()
	hops := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, srv.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := &http.Client{CheckRedirect: redirect.WithoutHeaders}
	resp, err := c.Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") || hops != 10 {
		t.Errorf("%d hops: %v", hops, err)
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
}
