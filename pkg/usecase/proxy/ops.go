package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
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
	Suffix      string
	Query       string
	Route       string
	Header      http.Header
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// ResponsesOp forwards a call on a stored response to the deployment that made it.
func (s *Proxy) ResponsesOp(ctx context.Context, in OpInput, w Sink) error {
	c := &call{s: s, in: CallInput{CallType: in.CallType, Route: in.Route, Header: in.Header, Auth: in.Auth, RequesterIP: in.RequesterIP},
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

// op sends the call to the deployment its response id names. An id that names a model group instead is
// routed as any call to the group, retries and fallbacks included, as LiteLLM's router takes the id's
// model_id for the call's model.
func (c *call) op(ctx context.Context, in OpInput, w Sink) (err error) {
	target, err := c.s.responseTarget(in.ResponseID)
	if err != nil {
		return err
	}
	var resp *llm.UpstreamResponse
	attempt := func(ctx context.Context, d llm.Deployment, _ map[string]any) (err error) {
		resp, err = c.sendOp(ctx, in, d)
		return err
	}
	res := router.Result{Group: target.group}
	if target.deployment != nil {
		res.Deployment = *target.deployment
		// LiteLLM's router serves the call as any other, so its usage counts it
		defer func() { c.s.router.CountAside(ctx, res.Deployment, false, c.countedTokens(c.response), err) }()
		err = attempt(ctx, res.Deployment, nil)
	} else {
		c.deployment, _ = c.s.deployments.Find(target.group)
		res, err = c.s.router.Run(ctx, router.Call{Group: target.group}, func(ctx context.Context, d llm.Deployment, params map[string]any) error {
			err := attempt(ctx, d, params)
			if svc, ok := errors.AsType[*hook.ServiceError](err); ok && svc.StatusCode == http.StatusNotFound {
				// the response is unknown, which says nothing of the deployment's health
				// (is_response_lookup_not_found): it must not cool the group down for other callers.
				// LiteLLM's usage counts it as any failure
				c.s.router.CountAside(ctx, d, false, 0, err)
				return router.Unsent(err)
			}
			return err
		})
		if nd, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
			c.last = nil
			w.Header().Set("retry-after", strconv.Itoa(nd.RetryAfter))
		}
	}
	if err != nil {
		return err
	}
	defer func() { res.Done(router.Outcome{Answered: true, Counted: c.countedTokens(c.response)}) }()
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if dec.Decode(&body) == nil && body != nil {
		c.response = body
		if id, _ := body["id"].(string); id != "" && id == llm.OriginalResponseID(in.ResponseID) {
			body["id"] = c.responseID(id)
			if raw, err = json.Marshal(body); err != nil {
				return err
			}
		}
	}
	res.Done(router.Outcome{Answered: true, Counted: c.countedTokens(c.response)})
	h := w.Header()
	c.routed(w, res)
	if c.unbilled() {
		// LiteLLM prices reading or managing a stored response at zero
		h.Set("x-litellm-response-cost", "0.0")
		setHeaders(h, cost.StreamHeaders())
	} else {
		c.costHeaders(h)
	}
	a := answerOf(res.Deployment, res.Group, resp)
	if target.deployment == nil {
		a.left = res.Remaining(ctx, res.Group)
	}
	c.answerHeaders(h, a, false)
	h["Content-Type"] = resp.Header.Values("Content-Type")
	c.writeHeader(ctx, w, body, resp.StatusCode)
	_, _ = w.Write(raw)
	c.logSuccess(ctx)
	return nil
}

// sendOp sends the call to d. The provider's error response is an error, for the router to retry.
func (c *call) sendOp(ctx context.Context, in OpInput, d llm.Deployment) (resp *llm.UpstreamResponse, err error) {
	c.deployment, c.last, c.req.Model = d, &d, d.ModelName
	defer func() {
		if err != nil && !router.IsFinal(err) {
			c.failures = append(c.failures, attemptFailure{err, d.ReadTimeout(false)})
		}
	}()
	header := forwardHeaders(d.API(in.CallType), in.Header)
	// LiteLLM's requests: only cancelling has a body, and only reading from Azure names no content type
	var body []byte
	if in.Method == http.MethodPost {
		body = []byte("{}")
	}
	if d.Provider != llm.ProviderAzure || in.Method != http.MethodGet {
		header.Set("Content-Type", "application/json")
	}
	resp, err = c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: d,
		Method:     in.Method,
		Path:       "/responses/" + llm.OriginalResponseID(in.ResponseID) + in.Suffix,
		Query:      in.Query,
		Header:     header,
		Body:       body,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		failed := resp // the deferred close runs once resp, the result, is nil
		defer func() { _ = failed.Body.Close() }()
		svc := providerError(d.Provider, failed)
		svc.Class, svc.StatusCode = llm.MapProviderError(d.Provider, svc.StatusCode, string(svc.Body))
		openAIError(svc, hook.CallTypeResponses)
		return nil, svc
	}
	if err := c.readAnswer(ctx, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// responseTarget is where the calls on a stored response go: to a deployment, or to a model group.
type responseTarget struct {
	deployment *llm.Deployment
	// group is the model group, as the response headers name it: the id of a deployment named by it
	group string
}

// responseTarget is what the id of a response names: a model group, as LiteLLM's router takes the
// name even of the deployment that made it if a group has it, else that deployment; an id that is the
// provider's, the only OpenAI deployment.
func (s *Proxy) responseTarget(responseID string) (responseTarget, error) {
	if d, ok := llm.DecodeResponseID(responseID); ok {
		dep, group := s.deployments.Find(d.ModelID)
		if !group {
			if dep, ok = s.deployments.FindByID(d.ModelID); !ok {
				return responseTarget{}, badRequest(fmt.Sprintf("the deployment of response %s (model_id=%s) is not configured", responseID, d.ModelID))
			}
		}
		if !dep.StoresResponses() {
			// a response translated from another API: nothing stores it
			return responseTarget{}, &hook.HTTPError{StatusCode: http.StatusNotFound,
				Detail: fmt.Sprintf("response %s was made by the %s deployment %s, which stores no responses", responseID, dep.Provider, dep.ID)}
		}
		if !group {
			return responseTarget{deployment: &dep, group: dep.ID}, nil
		}
		return responseTarget{group: dep.ModelName}, nil
	}
	if deps := s.deployments.OfProvider(llm.ProviderOpenAI); len(deps) == 1 {
		return responseTarget{deployment: &deps[0], group: deps[0].ModelName}, nil
	}
	return responseTarget{}, badRequest(fmt.Sprintf("response %s was not created through this proxy, and several deployments could hold it", responseID))
}

// CountTokens forwards POST /v1/messages/count_tokens to the model's deployment. No guardrail runs
// and nothing is logged: no model answers.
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
	w.Header()["Content-Type"] = resp.Header.Values("Content-Type")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return nil
}
