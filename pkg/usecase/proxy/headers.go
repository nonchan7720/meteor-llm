package proxy

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/shared/version"
)

// The headers LiteLLM's proxy answers a call with (get_custom_headers): what served it, how long it
// took, and the provider's own headers. Each API and translation keeps a part of them, as LiteLLM's
// response object can carry them or not.

// answer is what an answer to the client says of the deployment it came from.
type answer struct {
	deployment llm.Deployment
	// group is the model group that served the call
	group string
	// url is where the call was sent, when the gateway said
	url string
	// provider are the provider's own headers; nil for an answer that is not the provider's (one from
	// the cache)
	provider http.Header
	// left is what the group has left of its limits
	left router.Remaining
}

func answerOf(d llm.Deployment, group string, resp *llm.UpstreamResponse) answer {
	return answer{deployment: d, group: group, url: resp.URL, provider: resp.ProviderHeader()}
}

// passed is which of the provider's headers the client gets as they are, besides all of them as
// llm_provider-<name>.
type passed int

const (
	// passNone: none, and none prefixed either
	passNone passed = iota
	// passLimits: what is left of the rate limits (get_response_headers, process_azure_headers)
	passLimits
	// passResets: those, and when they reset (process_response_headers)
	passResets
	// passMapped: those, Anthropic's own rate limits under OpenAI's names (process_anthropic_headers)
	passMapped
)

var (
	limitHeaders = []string{
		"x-ratelimit-limit-requests", "x-ratelimit-remaining-requests",
		"x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens",
	}
	resetHeaders = []string{"x-ratelimit-reset-requests", "x-ratelimit-reset-tokens"}
)

// carried is what LiteLLM's answer to the call keeps: whether it names the api base, and which of the
// provider's headers it passes on. LiteLLM notes both on the response object, which the plain dict of
// a Messages answer cannot hold, nor the streams it translates to the Responses API or from it.
func (c *call) carried(d llm.Deployment, stream bool) (base bool, headers passed) {
	native := c.bridgeOf(d) == nil
	switch c.in.CallType {
	case hook.CallTypeSystemOne:
		return true, passNone
	case hook.CallTypeAnthropicMessages:
		switch {
		case stream && c.cache.hit:
			// LiteLLM's replay of a stream is an object of its own, whatever provider it came from
			return true, passNone
		case !stream || d.Provider == llm.ProviderOpenAI:
			return false, passNone
		case native:
			return true, passResets
		}
		return true, passNone
	case hook.CallTypeCompletion:
		if !stream && (d.Provider == llm.ProviderOpenAI || d.Provider == llm.ProviderAzure) {
			return true, passLimits
		}
		return true, passResets
	case hook.CallTypeDeleteResponses:
		return true, passNone
	case hook.CallTypeCancelResponses:
		if d.Provider == llm.ProviderAzure {
			// LiteLLM's Azure transformation of the answer leaves its headers out
			return true, passNone
		}
	case hook.CallTypeListInputItems:
		return false, passNone
	}
	switch {
	case native:
		return true, passResets
	case stream:
		return false, passNone
	case d.Provider == llm.ProviderAnthropic:
		return true, passMapped
	}
	return true, passResets
}

// bridgeOf is the translation the call needs for d, nil for none.
func (c *call) bridgeOf(d llm.Deployment) *bridge {
	b, _ := bridgeFor(c.in.CallType, d.API(c.in.CallType))
	return b
}

// answerHeaders sets the headers of an answer to the call, a stream's or not: a success, or the
// failure of a stream that opened.
func (c *call) answerHeaders(h http.Header, a answer, stream bool) {
	setHeader(h, "x-litellm-version", version.Version)
	setHeader(h, "x-litellm-model-id", a.deployment.ID)
	setHeader(h, "x-litellm-model-group", c.groupOf(a.group))
	// the deployment tried last, even one that refused the call after another's stream failed
	name := a.deployment
	if c.last != nil {
		name = *c.last
	}
	setHeader(h, "x-litellm-model-name", name.Model())
	base, headers := c.carried(a.deployment, stream)
	if base {
		setHeader(h, "x-litellm-model-api-base", reportedAPIBase(a))
	}
	if headers != passNone {
		providerHeaders(h, a.provider, headers)
		if id := h.Get("request-id"); id != "" && a.provider != nil {
			// LiteLLM takes the headers it processed through the same rules again
			h.Set("llm_provider-request-id", id)
		}
	}
	limitLeft(h, "tokens", a.left.Tokens)
	limitLeft(h, "requests", a.left.Requests)
	elapsed := milliseconds(time.Since(c.req.StartTime))
	setHeader(h, "x-litellm-response-duration-ms", pytext.FloatRepr(elapsed))
	if !c.stored() {
		setHeader(h, "x-litellm-overhead-duration-ms", pytext.FloatRepr(max(elapsed-milliseconds(c.providerTime), 0)))
	}
}

// limitLeft tells the client what the group has left of a limit, each part of it unless the provider's
// own headers told it (apply_remaining_usage_headers).
func limitLeft(h http.Header, unit string, l *router.Limit) {
	if l == nil {
		return
	}
	for what, n := range map[string]float64{"limit": l.Limit, "remaining": l.Left} {
		if name := "x-ratelimit-" + what + "-" + unit; h.Get(name) == "" {
			h.Set(name, strconv.FormatFloat(n, 'f', -1, 64))
		}
	}
}

// stored is whether the call is on a stored response.
func (c *call) stored() bool {
	switch c.in.CallType {
	case hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems:
		return true
	}
	return false
}

func milliseconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// reportedAPIBase is the api base LiteLLM names (get_api_base, _reported_api_base): the deployment's as
// the config gives it, without its query, else OpenAI's; not one an environment variable gives. A
// Bedrock call that went to another host than the configured one names that host. Unlike LiteLLM, it
// leaves out a user name and password written into the URL: the client must not get the provider's.
func reportedAPIBase(a answer) string {
	d := a.deployment
	base := d.ConfiguredAPIBase
	if base == "" && d.Provider == llm.ProviderOpenAI {
		base = "https://api.openai.com"
	}
	if base != "" && a.url != "" && d.Provider == llm.ProviderBedrock {
		if called := origin(a.url); called != origin(base) {
			base = called
		}
	}
	base, _, _ = strings.Cut(llm.WithoutUserinfo(base), "?")
	return base
}

// origin is the scheme and host of a URL, without its credentials.
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// attemptFailure is an attempt that failed, with the timeout it was made with.
type attemptFailure struct {
	err     error
	timeout time.Duration
}

// failureHeaders sets the headers LiteLLM's proxy answers a call that failed with err with: the
// deployment tried last, the timeout it was called with and, except on the Messages API, the headers
// of the provider's error response. A System One failure names no model id, a Messages one no model name;
// a Chat Completions one does not name the version.
func (c *call) failureHeaders(h http.Header, err error) {
	messages := c.in.CallType == hook.CallTypeAnthropicMessages
	if c.in.CallType != hook.CallTypeCompletion {
		setHeader(h, "x-litellm-version", version.Version)
	}
	he, _ := errors.AsType[*hook.HTTPError](err)
	if he != nil && he.Refused == hook.RefusedBeforeParams && messages {
		// a thread to continue is refused before the call is routed
		return
	}
	if c.last != nil && c.sys == nil {
		setHeader(h, "x-litellm-model-id", c.last.ID)
	}
	if c.last != nil && !messages {
		setHeader(h, "x-litellm-model-name", c.last.Model())
	}
	for _, f := range c.failures {
		if errors.Is(f.err, err) {
			setHeader(h, "x-litellm-timeout", pytext.FloatRepr(f.timeout.Seconds()))
			break
		}
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && !messages {
		for k, vs := range svc.Header {
			if k != "Content-Type" {
				h[k] = vs
			}
		}
	}
}

// providerHeaders adds the provider's response headers to h as LiteLLM passes them on: every one as
// llm_provider-<name>, those pass names as they are, and the request id as request-id. The others are
// not: a provider sets none of the proxy's own headers (its security headers, x-litellm-*). Unlike
// LiteLLM, it leaves out the provider's cookies and other credentials: they are the proxy's, not the
// client's.
func providerHeaders(h, provider http.Header, pass passed) {
	if provider == nil {
		return
	}
	for k, vs := range provider {
		// httpx joins the values of a header sent more than once
		v := strings.Join(vs, ", ")
		if callback.IsCredentialResponseHeader(k, v) {
			continue
		}
		setHeader(h, "llm_provider-"+k, v)
	}
	names := limitHeaders
	if pass != passLimits {
		names = append(slices.Clip(names), resetHeaders...)
	}
	for _, k := range names {
		setHeader(h, k, strings.Join(provider.Values(k), ", "))
	}
	if pass == passMapped {
		for _, unit := range []string{"requests", "tokens"} {
			for _, what := range []string{"limit", "remaining"} {
				v := provider.Get("anthropic-ratelimit-" + unit + "-" + what)
				setHeader(h, "x-ratelimit-"+what+"-"+unit, v)
				setHeader(h, "llm_provider-x-ratelimit-"+what+"-"+unit, v)
			}
		}
	}
	setHeader(h, "request-id", cmp.Or(provider.Get("request-id"), provider.Get("x-request-id")))
}

// errorHeaders are the headers of a provider's error response as LiteLLM passes them on
// (get_response_headers).
func errorHeaders(resp *llm.UpstreamResponse) http.Header {
	h := http.Header{}
	providerHeaders(h, resp.ProviderHeader(), passLimits)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		h.Set("Content-Type", ct)
	}
	return h
}

// setHeader sets a header as LiteLLM's proxy does: not one without a value ("None" is Python's), nor
// one Latin-1 cannot encode, which it sends the others in.
func setHeader(h http.Header, name, value string) {
	if value == "" || value == "None" {
		return
	}
	if utf8.ValidString(value) {
		encoded := make([]byte, 0, len(value))
		for _, r := range value {
			if r > 0xff {
				return
			}
			encoded = append(encoded, byte(r))
		}
		value = string(encoded)
	}
	h.Set(name, value)
}
