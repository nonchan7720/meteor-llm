// Package llm is the model side of the proxy: the deployments requests go to, how a response id
// names its deployment, and the gateway port the infrastructure implements to reach a provider.
package llm

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Provider is the API a deployment speaks (LiteLLM's custom_llm_provider).
type Provider string

const (
	// ProviderOpenAI is an OpenAI-compatible API (the Responses API).
	ProviderOpenAI Provider = "openai"
	// ProviderAnthropic is the Anthropic Messages API.
	ProviderAnthropic Provider = "anthropic"
)

// ProviderOf is the provider a call type is forwarded to, or "" for none.
//
// TODO(cross-format): requests are forwarded only to a deployment of the API they were written for.
// Translating between the Responses API and the Messages API (a Responses request to an Anthropic
// deployment and back) is the next step.
func ProviderOf(callType hook.CallType) Provider {
	switch callType {
	case hook.CallTypeResponses, hook.CallTypeGetResponses, hook.CallTypeDeleteResponses,
		hook.CallTypeCancelResponses, hook.CallTypeListInputItems:
		return ProviderOpenAI
	case hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens:
		return ProviderAnthropic
	}
	return ""
}

// Deployment is one entry of model_list: where requests for ModelName go.
type Deployment struct {
	// ModelName is the name clients ask for (the model group).
	ModelName string
	// ID identifies the deployment (model_info.id, else the model name).
	ID            string
	Provider      Provider
	UpstreamModel string
	// APIBase is the provider's base URL; empty for the provider's default.
	APIBase      string
	APIKey       string
	Timeout      time.Duration
	ExtraHeaders map[string]string
}

// Deployments are the configured deployments, in config order.
type Deployments struct {
	list []Deployment
}

// NewDeployments returns the deployments.
func NewDeployments(list []Deployment) *Deployments {
	return &Deployments{list: list}
}

// Find is the first deployment of the model group.
func (d *Deployments) Find(modelName string) (Deployment, bool) {
	for _, dep := range d.list {
		if dep.ModelName == modelName {
			return dep, true
		}
	}
	return Deployment{}, false
}

// FindByID is the deployment with the id.
func (d *Deployments) FindByID(id string) (Deployment, bool) {
	for _, dep := range d.list {
		if dep.ID == id {
			return dep, true
		}
	}
	return Deployment{}, false
}

// OfProvider lists the deployments of a provider.
func (d *Deployments) OfProvider(p Provider) []Deployment {
	var out []Deployment
	for _, dep := range d.list {
		if dep.Provider == p {
			out = append(out, dep)
		}
	}
	return out
}

// Names lists the model groups, in config order.
func (d *Deployments) Names() []string {
	var out []string
	seen := map[string]bool{}
	for _, dep := range d.list {
		if !seen[dep.ModelName] {
			seen[dep.ModelName] = true
			out = append(out, dep.ModelName)
		}
	}
	return out
}

// DecodedResponseID is what a proxy response id carries.
type DecodedResponseID struct {
	Provider   string
	ModelID    string
	ResponseID string
}

const responseIDPrefix = "resp_"

// EncodeResponseID is the response id the client sees: the provider's id with the deployment that
// made it, so later calls on it (GET, DELETE, previous_response_id) reach the same deployment
// (LiteLLM's _build_responses_api_response_id).
func EncodeResponseID(provider, modelID, responseID string) string {
	raw := "litellm:custom_llm_provider:" + provider + ";model_id:" + modelID + ";response_id:" + responseID
	return responseIDPrefix + base64.StdEncoding.EncodeToString([]byte(raw))
}

// DecodeResponseID reads a response id made by EncodeResponseID.
func DecodeResponseID(id string) (DecodedResponseID, bool) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(id, responseIDPrefix))
	if err != nil {
		return DecodedResponseID{}, false
	}
	var out DecodedResponseID
	found := false
	for part := range strings.SplitSeq(string(b), ";") {
		key, value, _ := strings.Cut(part, ":")
		switch key {
		case "litellm":
			// "litellm:custom_llm_provider:<provider>"
			if p, ok := strings.CutPrefix(value, "custom_llm_provider:"); ok {
				out.Provider = p
			}
		case "model_id":
			out.ModelID = value
		case "response_id":
			out.ResponseID = value
			found = true
		}
	}
	return out, found
}

// OriginalResponseID is the provider's id of a response id (the id itself if it is not encoded).
func OriginalResponseID(id string) string {
	if d, ok := DecodeResponseID(id); ok {
		return d.ResponseID
	}
	return id
}

// UpstreamRequest is a call to a deployment.
type UpstreamRequest struct {
	Deployment Deployment
	Method     string
	// Path is the API path under the provider's base, e.g. "/responses" or "/v1/messages".
	Path  string
	Query string
	// Header holds the client headers to forward (e.g. anthropic-version).
	Header http.Header
	Body   []byte
}

// UpstreamResponse is the provider's answer; the caller closes Body.
type UpstreamResponse struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
}

// Gateway sends requests to providers.
type Gateway interface {
	Send(ctx context.Context, req UpstreamRequest) (*UpstreamResponse, error)
}
