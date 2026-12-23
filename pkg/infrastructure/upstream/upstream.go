// Package upstream sends requests to providers over HTTP: the llm.Gateway of the proxy.
package upstream

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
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

// New returns a Gateway that uses client.
func New(client *http.Client) *Gateway {
	return &Gateway{client: client}
}

// Send sends req. A provider's error status is a response, not an error; an error is a failure to
// reach the provider (a context.DeadlineExceeded one when the deployment's timeout passed). The
// timeout bounds the wait for the answer's headers, then each read of its body, as LiteLLM's aiohttp
// transport (sock_read) does; a failure reading the body is an llm.ReadError.
func (g *Gateway) Send(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	resp, err := g.send(ctx, req)
	if err == nil {
		return resp, nil
	}
	// also an endpoint that is no URL: the error quotes it
	bases := []string{req.Deployment.APIBase, req.Deployment.AWS.RuntimeEndpoint}
	if se, ok := errors.AsType[*llm.SendError](err); ok {
		// the caller takes its Err out
		se.Err = llm.SafeURLError(se.Err, bases...)
	}
	return nil, llm.SafeURLError(err, bases...)
}

func (g *Gateway) send(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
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
	if httpReq.Header.Get("Accept-Encoding") == "" {
		// what net/http asks for by itself, but then it hides how the answer was framed: see decoded
		httpReq.Header.Set("Accept-Encoding", "gzip")
	}
	resp, err := g.client.Do(httpReq)
	if err != nil {
		idle.cancel()
		if idle.expired() {
			err = fmt.Errorf("no answer within %s: %w", req.Deployment.ReadTimeout(req.Stream), context.DeadlineExceeded)
		}
		return nil, &llm.SendError{URL: logged, Err: err}
	}
	provider := providerHeader(resp)
	header, answer := decoded(resp)
	return &llm.UpstreamResponse{
		StatusCode: resp.StatusCode,
		Header:     header,
		Body:       newReadErrorBody(answer, idle),
		URL:        logged,
		Provider:   provider,
	}, nil
}

// decoded is the answer without its compression, and the headers that then describe it.
func decoded(resp *http.Response) (http.Header, io.ReadCloser) {
	if !strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		return resp.Header, resp.Body
	}
	h := resp.Header.Clone()
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	return h, &gzipBody{ReadCloser: resp.Body}
}

// gzipBody decompresses a body as it is read: the first read waits for the gzip header.
type gzipBody struct {
	io.ReadCloser
	gz  *gzip.Reader
	err error
}

func (b *gzipBody) Read(p []byte) (int, error) {
	if b.gz == nil && b.err == nil {
		b.gz, b.err = gzip.NewReader(b.ReadCloser)
	}
	if b.err != nil {
		return 0, b.err
	}
	return b.gz.Read(p)
}

// providerHeader are the headers of resp as the provider sent them: with the chunked framing net/http
// takes out of them, which LiteLLM passes on too.
func providerHeader(resp *http.Response) http.Header {
	h := resp.Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	if len(resp.TransferEncoding) > 0 {
		h["Transfer-Encoding"] = resp.TransferEncoding
	}
	return h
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
