// Package proxy is the use case of the LLM proxy: a call to /v1/responses or /v1/messages goes through
// the guardrails and callback hooks (LiteLLM's proxy hook lifecycle) and is forwarded to the
// deployment the router picks. When that deployment speaks another API (the Messages API, the
// Responses API, Bedrock Converse or InvokeModel), the request, the response and the stream are
// translated on the way.
//
// Each call is priced as LiteLLM prices it (pkg/domain/cost) and, with WithSpend, counted against
// the cost keys its client names (pkg/domain/spend); a call to a scope that spent its budget is
// refused. The provider answers a call whether its client waits or not: a client that leaves does not
// cancel the call, whose answer is read to the end and counted.
package proxy

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
)

// Sink is where the response goes (an http.ResponseWriter that can flush).
type Sink interface {
	Header() http.Header
	WriteHeader(status int)
	Write(p []byte) (int, error)
	Flush()
}

// CallInput is a client's call.
type CallInput struct {
	CallType hook.CallType
	Route    string
	Body     []byte
	// Header is the client's request headers.
	Header http.Header
	// Host is the client's Host header.
	Host        string
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// Proxy proxies calls.
type Proxy struct {
	deployments *llm.Deployments
	router      *router.Router
	gateway     llm.Gateway
	guardrails  []guardrail.Guardrail
	callbacks   *callback.Manager
	// tokens estimates a request's input tokens for the router's tpm limits; nil for none.
	tokens *tokens.Counter
	// costs prices the calls; spend counts their cost against the scopes their headers name (nil
	// for none)
	costs        *cost.Map
	capabilities *cost.Capabilities // what costs says of the models
	adjustments  cost.Adjustments
	spend        *spend.Tracker
	spendHeaders spend.Headers
	// background are the background responses charged lately: a later read of one is not charged
	background *recentSet
	// cache is the response cache, nil for none
	cache *responseCache
	// autoRouters are the routers of the auto_router/complexity_router model groups, by name
	autoRouters map[string]*autoRouter
}

// chargedBackground is how many background responses a proxy remembers it charged.
const chargedBackground = 100_000

// Option sets up a Proxy.
type Option func(*Proxy)

// WithRouter serves the calls with r (the router of the same deployments) instead of a router with
// LiteLLM's default settings.
func WithRouter(r *router.Router) Option { return func(s *Proxy) { s.router = r } }

// WithTokenCounter estimates the input tokens of a request, for the tpm limits of latency- and
// usage-based routing, with c. Without it a request counts no input tokens.
func WithTokenCounter(c *tokens.Counter) Option { return func(s *Proxy) { s.tokens = c } }

// New returns the proxy of the deployments. Guardrails run in their order; callbacks log every call
// and their hooks run on it.
func New(deployments *llm.Deployments, gateway llm.Gateway, guardrails []guardrail.Guardrail, callbacks *callback.Manager, opts ...Option) *Proxy {
	s := &Proxy{deployments: deployments, gateway: gateway, guardrails: guardrails, callbacks: callbacks, costs: cost.Default(),
		background: newRecentSet(chargedBackground)}
	for _, o := range opts {
		o(s)
	}
	if s.router == nil {
		// the default strategy is always valid
		s.router, _ = router.New(deployments.All(), router.DefaultSettings())
	}
	s.capabilities = capabilities(s.costs, deployments.All())
	s.buildAutoRouters()
	return s
}

// capabilities is what the cost map says of the models of the deployments, which LiteLLM's Router
// registers in it.
func capabilities(m *cost.Map, deployments []llm.Deployment) *cost.Capabilities {
	if m == nil {
		m = cost.Default()
	}
	registered := make([]cost.Registration, len(deployments))
	for i, d := range deployments {
		id, _ := d.Info["id"].(string)
		registered[i] = cost.Registration{Provider: string(d.Provider), Model: d.UpstreamModel, ID: id, Info: d.Info}
	}
	return m.Capabilities(registered)
}

// Models lists the model groups clients can ask for.
func (s *Proxy) Models() []string {
	return s.deployments.Names()
}

// forwardedHeaders are the client headers each API forwards upstream.
var forwardedHeaders = map[llm.Provider][]string{
	llm.ProviderOpenAI:    {"OpenAI-Beta"},
	llm.ProviderAnthropic: {"Anthropic-Version", "Anthropic-Beta"},
}

func forwardHeaders(p llm.Provider, from http.Header) http.Header {
	out := http.Header{}
	for _, k := range forwardedHeaders[p] {
		if vs := from.Values(k); len(vs) > 0 {
			out[http.CanonicalHeaderKey(k)] = vs
		}
	}
	return out
}

// withBetas adds betas to the anthropic-beta header, after the client's own and each once.
func withBetas(h http.Header, betas []string) http.Header {
	if len(betas) == 0 {
		return h
	}
	var all []string
	for _, v := range h.Values("Anthropic-Beta") {
		for b := range strings.SplitSeq(v, ",") {
			if b = strings.TrimSpace(b); b != "" && !slices.Contains(all, b) {
				all = append(all, b)
			}
		}
	}
	for _, b := range betas {
		if !slices.Contains(all, b) {
			all = append(all, b)
		}
	}
	h.Set("Anthropic-Beta", strings.Join(all, ", "))
	return h
}

// guardrailsFor are the guardrails that run on the event of this request.
func (s *Proxy) guardrailsFor(req *hook.Request, event guardrail.EventHook) []guardrail.Guardrail {
	var out []guardrail.Guardrail
	for _, g := range s.guardrails {
		if g.Base().ShouldRun(req, event) {
			out = append(out, g)
		}
	}
	return out
}

// contextCanceled reports whether the client went away.
func contextCanceled(ctx context.Context) bool {
	return ctx.Err() != nil
}
