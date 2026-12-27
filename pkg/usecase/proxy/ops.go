package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// OpInput is a call on a stored response: GET or DELETE /v1/responses/{id},
// POST /v1/responses/{id}/cancel, GET /v1/responses/{id}/input_items.
type OpInput struct {
	CallType hook.CallType
	Method   string
	// ResponseID is the id the client has (as the proxy encoded it, or the provider's).
	ResponseID string
	// Suffix is the path after the id ("", "/cancel" or "/input_items").
	Suffix string
	Query  string
	// Body is the request's body, which only LiteLLM's hooks read.
	Body        []byte
	Route       string
	Header      http.Header
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// ResponsesOp forwards a call on a stored response to the deployment that made it.
func (s *Proxy) ResponsesOp(ctx context.Context, in OpInput, w Sink) error {
	c := &call{s: s, stored: true, in: CallInput{CallType: in.CallType, Route: in.Route, Header: in.Header, Auth: in.Auth, RequesterIP: in.RequesterIP},
		req: &hook.Request{CallType: in.CallType, Route: in.Route, Headers: in.Header, CallID: ids.UUID(), Auth: in.Auth, StartTime: time.Now()}}
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	if c.s.spend != nil {
		// a background response read is charged to the scopes the read names: a read whose headers
		// name none it may is refused, as a call is, rather than charged to none
		scopes, err := c.costScopes()
		if err != nil {
			return c.fail(ctx, w, err)
		}
		c.scopes = scopes
	}
	if err := c.op(ctx, in, w); err != nil {
		return c.fail(ctx, w, err)
	}
	return nil
}

func (c *call) op(ctx context.Context, in OpInput, w Sink) error {
	original := llm.OriginalResponseID(in.ResponseID)
	dep, err := c.s.responseDeployment(in.ResponseID)
	if err != nil {
		return err
	}
	w.Header().Set("x-litellm-model-id", dep.ID)
	if body, ok := decodeBody(in.Body); ok {
		c.req.Body = body
		c.req.Auth.EndUserID = cmp.Or(c.req.Auth.EndUserID, hook.EndUser(in.Header, body))
		// refused before the call is routed: its log names no model
		if err := c.checkThread(ctx); err != nil {
			return err
		}
	}
	c.deployment = dep
	c.req.Model = dep.ModelName
	dep.ExtraHeaders = c.extraHeaders()
	resp, err := c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: dep,
		Method:     in.Method,
		Path:       "/responses/" + original + in.Suffix,
		Query:      in.Query,
		Header:     forwardHeaders(dep.API(in.CallType), in.Header),
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return providerError(dep.Provider, resp)
	}
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	if err != nil {
		return unreachable(ctx, dep.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if dec.Decode(&body) == nil && body != nil {
		c.response = body
		if id, _ := body["id"].(string); id == original && id != "" {
			body["id"] = c.responseID(id)
			if raw, err = json.Marshal(body); err != nil {
				return err
			}
		}
	}
	c.writeHeader(ctx, w, resp.Header, body, resp.StatusCode)
	_, _ = w.Write(raw)
	c.logSuccess(ctx)
	return nil
}

// responseDeployment is the deployment that holds a response: the one its id names, else the only
// OpenAI deployment.
func (s *Proxy) responseDeployment(responseID string) (llm.Deployment, error) {
	if d, ok := llm.DecodeResponseID(responseID); ok {
		if dep, ok := s.deployments.FindByID(d.ModelID); ok {
			if !dep.StoresResponses() {
				// a response translated from another API: nothing stores it
				return llm.Deployment{}, &hook.HTTPError{StatusCode: http.StatusNotFound,
					Detail: fmt.Sprintf("response %s was made by the %s deployment %s, which stores no responses", responseID, dep.Provider, dep.ID)}
			}
			return dep, nil
		}
		return llm.Deployment{}, badRequest(fmt.Sprintf("the deployment of response %s (model_id=%s) is not configured", responseID, d.ModelID))
	}
	if deps := s.deployments.OfProvider(llm.ProviderOpenAI); len(deps) == 1 {
		return deps[0], nil
	}
	return llm.Deployment{}, badRequest(fmt.Sprintf("response %s was not created through this proxy, and several deployments could hold it", responseID))
}

// CountTokens forwards POST /v1/messages/count_tokens to the model's deployment. No guardrail runs
// and nothing is logged: no model answers. The thread it names must be the caller's, though LiteLLM does not
// check: its count would tell how long another key's conversation is.
func (s *Proxy) CountTokens(ctx context.Context, in CallInput, w Sink) error {
	c := &call{s: s, in: in, req: &hook.Request{CallType: in.CallType, Route: in.Route, Headers: in.Header, Auth: in.Auth, CallID: ids.UUID()}}
	// the call has an id as any other, but a body that is no JSON object (see fail)
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	if err := c.parse(); err != nil {
		if c.unreadable {
			w.Header().Del("x-litellm-call-id")
		}
		return err
	}
	if err := c.checkThread(ctx); err != nil {
		return err
	}
	if err := c.use(c.deployment); err != nil {
		return err
	}
	if c.bridge != nil {
		return badRequest(fmt.Sprintf("model=%s is an %s deployment, which cannot count tokens of a Messages request", c.req.Model, c.deployment.Provider))
	}
	body, err := c.upstreamBody(nil)
	if err != nil {
		return err
	}
	resp, err := c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: c.deployment,
		Method:     http.MethodPost,
		Path:       upstreamPath(in.CallType),
		Header:     forwardHeaders(c.deployment.API(in.CallType), in.Header),
		Body:       body,
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return providerError(c.deployment.Provider, resp)
	}
	maps.Copy(w.Header(), clientHeaders(resp.Header))
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return nil
}
