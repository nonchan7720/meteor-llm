// Package redirect is how the callbacks that post logs follow a redirect.
package redirect

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// maxRedirects is net/http's own limit.
const maxRedirects = 10

// kept are the headers that describe the body. They are all that another host receives.
var kept = map[string]bool{"Content-Type": true, "Content-Encoding": true}

// WithoutHeaders is the CheckRedirect of a client whose headers may hold credentials, whatever their
// names. Redirects are followed as LiteLLM's HTTP client follows them: 301, 302 and 303 with a GET,
// 307 and 308 with the body again. On purpose, another origin receives none of the configured headers,
// nor a Referer, which would quote the endpoint, and they stay out for the rest of the chain, even back
// at the first host.
func WithoutHeaders(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	// net/http starts each hop from the first request's headers, so the whole chain is looked at
	to := req.URL
	for _, r := range slices.Backward(via) {
		from := r.URL
		if !sameOrigin(from, to) && !upgraded(from, to) {
			for k := range req.Header {
				if !kept[k] {
					delete(req.Header, k)
				}
			}
			return nil
		}
		to = from
	}
	return nil
}

// sameOrigin is httpx's test for the headers that may follow a redirect.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// upgraded reports a redirect of the same host from HTTP to HTTPS, on the default ports; httpx keeps
// the headers there too.
func upgraded(from, to *url.URL) bool {
	return strings.EqualFold(from.Hostname(), to.Hostname()) &&
		from.Scheme == "http" && port(from) == "80" && to.Scheme == "https" && port(to) == "443"
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
