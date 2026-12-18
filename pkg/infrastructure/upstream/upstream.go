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
	// DefaultAnthropicVersion is sent when the client does not name a version.
	DefaultAnthropicVersion = "2023-06-01"
)

// Gateway sends requests with an HTTP client.
type Gateway struct {
	client  *http.Client
	bedrock bedrockClients
}

var _ llm.Gateway = (*Gateway)(nil)

// New returns a Gateway that uses client.
func New(client *http.Client) *Gateway {
	return &Gateway{client: client}
}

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
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, URL(req.Deployment, req.Path, req.Query), body)
	if err != nil {
		idle.cancel()
		return nil, err
	}
	for k, vs := range req.Header {
		for _, v := range vs {
			httpReq.Header.Add(k, v)
		}
	}
	if req.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	setAuth(httpReq.Header, req.Deployment)
	for k, v := range req.Deployment.ExtraHeaders {
		httpReq.Header.Set(k, v)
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
		URL:        URL(req.Deployment, req.Path, ""),
	}, nil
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
// /v1/messages, as LiteLLM accepts.
func URL(d llm.Deployment, path, query string) string {
	base := strings.TrimRight(d.APIBase, "/")
	switch d.Provider {
	case llm.ProviderAnthropic:
		if base == "" {
			base = defaultAnthropicBase
		}
		base = strings.TrimSuffix(base, "/v1/messages")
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
