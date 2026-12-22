// Package upstream sends requests to providers over HTTP: the llm.Gateway of the proxy.
package upstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

const (
	defaultOpenAIBase    = "https://api.openai.com/v1"
	defaultAnthropicBase = "https://api.anthropic.com"
	// defaultTypeSafeBase is TYPESAFE_API_BASE's default (TypeSafeDecisionsConfig).
	defaultTypeSafeBase = "https://api.typesafe.ai"
	// DefaultAnthropicVersion is sent when the client does not name a version.
	DefaultAnthropicVersion = "2023-06-01"
)

// Gateway sends requests with an HTTP client.
type Gateway struct {
	client  *http.Client
	bedrock bedrockClients
	azure   azureTokens
}

var _ llm.Gateway = (*Gateway)(nil)

// New returns a Gateway that uses client. A redirect to another host is followed without the headers that
// may hold credentials (Go, as LiteLLM's httpx, drops the Authorization alone).
func New(client *http.Client) *Gateway {
	c := *client
	next := client.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if first := via[0].URL; req.URL.Host != first.Host || req.URL.Scheme != first.Scheme {
			for k := range req.Header {
				if !redirectedHeaders[k] {
					req.Header.Del(k)
				}
			}
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}
	return &Gateway{client: &c}
}

// maxRedirects is Go's default.
const maxRedirects = 10

// redirectedHeaders are the headers of a call another host gets.
var redirectedHeaders = map[string]bool{"Accept": true, "Accept-Encoding": true, "Content-Type": true, "User-Agent": true, "Anthropic-Version": true}

// Send sends req. A provider's error status is a response, not an error; an error is a failure to
// reach the provider (a context.DeadlineExceeded one when the deployment's timeout passed). The
// timeout bounds the wait for the answer's headers, then each read of its body, as LiteLLM's aiohttp
// transport (sock_read) does; a failure reading the body is an llm.ReadError.
func (g *Gateway) Send(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	if req.Deployment.Provider == llm.ProviderBedrock {
		return g.sendBedrock(ctx, req)
	}
	var idle *idleTimer
	if t := req.Deployment.ReadTimeout(req.Stream); t > 0 {
		ctx, idle = newIdleTimer(ctx, t)
	}
	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	target, logged := URL(req.Deployment, req.Path, req.Query), URL(req.Deployment, req.Path, "")
	azureChat := req.Deployment.Provider == llm.ProviderAzure && req.Path == llm.AzureChatPath
	switch {
	case azureChat:
		model := azureChatModel(req.Body, req.Deployment)
		var err error
		if target, err = AzureChatURL(req.Deployment, model, req.Query); err != nil {
			idle.cancel()
			return nil, err
		}
		logged, _ = AzureChatURL(req.Deployment, model, "")
	case req.Deployment.Provider == llm.ProviderAzure:
		var err error
		if target, err = AzureURL(req.Deployment, req.Path, req.Query); err != nil {
			idle.cancel()
			return nil, err
		}
		logged, _ = AzureURL(req.Deployment, req.Path, "")
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, target, body)
	if err != nil {
		idle.cancel()
		return nil, errInvalidEndpoint(req.Deployment)
	}
	for k, vs := range req.Header {
		for _, v := range vs {
			httpReq.Header.Add(k, v)
		}
	}
	if req.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if req.Deployment.Provider == llm.ProviderAzure {
		// the deployment's extra_headers come first: an api-key among them is the call's credential,
		// as LiteLLM keeps one it is given
		setExtraHeaders(httpReq.Header, req.Deployment)
		auth := g.azureAuth
		if azureChat {
			auth = func(ctx context.Context, h http.Header, d llm.Deployment) error {
				_, v1 := azureChatAPIVersion(azureBasePath(d.APIBase), d.Azure)
				return g.azureChatAuth(ctx, h, d, v1)
			}
		}
		if err := auth(ctx, httpReq.Header, req.Deployment); err != nil {
			idle.cancel()
			return nil, err
		}
	} else {
		setAuth(httpReq.Header, req.Deployment)
		if req.Deployment.Provider != llm.ProviderTypeSafe {
			// a System One call carries its extra headers itself: the body's, else the deployment's
			setExtraHeaders(httpReq.Header, req.Deployment)
		}
	}
	if o := req.Deployment.Organization; o != "" && req.Deployment.Provider == llm.ProviderOpenAI && req.Path == llm.OpenAIChatPath &&
		httpReq.Header.Get("OpenAI-Organization") == "" {
		httpReq.Header.Set("OpenAI-Organization", o)
	}
	resp, err := g.client.Do(httpReq)
	if err != nil {
		idle.cancel()
		if idle.expired() {
			return nil, fmt.Errorf("no answer within %s: %w", req.Deployment.ReadTimeout(req.Stream), context.DeadlineExceeded)
		}
		return nil, err
	}
	return &llm.UpstreamResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
		Body:       newReadErrorBody(resp.Body, idle),
		URL:        logged,
	}, nil
}

// errInvalidEndpoint is the error of a deployment whose endpoint is no URL. It quotes none of it, not the
// part url.Parse names either: the endpoint may hold credentials.
func errInvalidEndpoint(d llm.Deployment) error {
	return fmt.Errorf("%s: the endpoint (api_base) of %s is not a valid URL", d.Provider, d.ID)
}

func setExtraHeaders(h http.Header, d llm.Deployment) {
	for k, v := range d.ExtraHeaders {
		h.Set(k, v)
	}
}

func setAuth(h http.Header, d llm.Deployment) {
	switch d.Provider {
	case llm.ProviderAnthropic:
		if d.APIKey != "" {
			h.Set("X-Api-Key", d.APIKey)
		}
		if h.Get("Anthropic-Version") == "" {
			h.Set("Anthropic-Version", DefaultAnthropicVersion)
		}
	default:
		if d.APIKey != "" {
			h.Set("Authorization", "Bearer "+d.APIKey)
		}
	}
}

// URL is where path of the deployment's API is. An Anthropic api_base may end with /v1 or
// /v1/messages, and a TypeSafe one with /v1, as LiteLLM accepts.
func URL(d llm.Deployment, path, query string) string {
	base := strings.TrimRight(d.APIBase, "/")
	switch d.Provider {
	case llm.ProviderAnthropic:
		if base == "" {
			base = defaultAnthropicBase
		}
		base = strings.TrimSuffix(base, "/v1/messages")
		base = strings.TrimSuffix(base, "/v1")
	case llm.ProviderTypeSafe:
		// get_complete_url: the base with or without /v1, then /v1/systemone
		if base == "" {
			base = defaultTypeSafeBase
		}
		base = strings.TrimSuffix(base, "/v1")
	default:
		if base == "" {
			base = defaultOpenAIBase
		}
	}
	u := base + path
	if query != "" {
		u += "?" + query
	}
	return u
}
