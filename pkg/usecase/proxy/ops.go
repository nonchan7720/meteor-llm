package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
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

func (c *call) op(ctx context.Context, in OpInput, w Sink) error {
	addressed, err := c.s.responseIDs.Authorize(in.ResponseID, in.Auth)
	if err != nil {
		// refused before it is sent: LiteLLM tells a breakdown of zeros
		setHeaders(w.Header(), cost.StreamHeaders())
		return err
	}
	c.addressed = addressed
	original := llm.OriginalResponseID(addressed.ID)
	if !pathSegment(original) {
		setHeaders(w.Header(), cost.StreamHeaders())
		return badRequest(fmt.Sprintf("%q is not the id of a response", original))
	}
	dep, err := c.s.responseDeployment(addressed.ID)
	if err != nil {
		setHeaders(w.Header(), cost.StreamHeaders())
		return err
	}
	c.deployment = dep
	c.req.Model = dep.ModelName
	w.Header().Set("x-litellm-model-id", dep.ID)
	resp, err := c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: dep,
		Method:     in.Method,
		Path:       "/responses/" + original + in.Suffix,
		Query:      in.Query,
		Header:     forwardHeaders(dep.API(in.CallType), in.Header),
		Stream:     in.CallType == hook.CallTypeGetResponses && streamAsked(in.Query),
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return providerError(dep.Provider, resp)
	}
	if in.CallType == hook.CallTypeGetResponses && hasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		c.opStream(ctx, w, resp)
		return nil
	}
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	if err != nil {
		return unreachable(ctx, dep.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	var logged string
	if dec.Decode(&body) == nil && body != nil {
		c.response = body
		c.giveItems(ctx, body)
		if id, _ := body["id"].(string); id != "" && in.CallType != hook.CallTypeListInputItems {
			body["id"], logged = c.advertise(c.responseID(id))
			if in.CallType == hook.CallTypeDeleteResponses && body["id"] == logged {
				// a deletion is answered with the id the client holds, else the provider's
				body["id"] = id
			}
			if raw, err = json.Marshal(body); err != nil {
				return err
			}
		}
	}
	c.writeHeader(ctx, w, resp.Header, body, resp.StatusCode)
	_, _ = w.Write(raw)
	if logged != "" {
		body["id"] = logged
	}
	c.logSuccess(ctx)
	return nil
}

// streamAsked is whether the query asks for the response as a stream, which the deployment's stream_timeout bounds.
func streamAsked(query string) bool {
	values, _ := url.ParseQuery(query)
	return strings.EqualFold(values.Get("stream"), "true")
}

// pathSegment is whether id can only be one segment of a URL's path, wherever on the way to the provider's API the
// path is unescaped or its dots resolved. More would reach another API of the provider's with the deployment's key.
func pathSegment(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\?#%`) && !strings.ContainsFunc(id, unicode.IsControl)
}

// opStream relays the events of a response read as a stream (GET /v1/responses/{id}?stream=true), each
// with the id the client gets for it. A stream that breaks off, or that tells of a response that failed, is
// logged as a failure.
func (c *call) opStream(ctx context.Context, w Sink, resp *llm.UpstreamResponse) {
	c.req.Stream = true
	c.writeHeader(ctx, w, resp.Header, nil, resp.StatusCode)
	defer c.recordItems(ctx)
	ids, assembler := &streamIDs{c: c}, apiformat.NewStreamAssembler(hook.CallTypeResponses)
	seen := &nativeStream{ct: hook.CallTypeResponses}
	// ended is whether the response's last event came: what comes after it, or does not, is no failure
	ended := false
	// log sets the response before it is logged: a background response the stream tells finished is
	// charged however the stream ends
	log := func(err error) {
		c.response = assembler.Response()
		c.whole = ended && c.response != nil
		if c.response != nil && ids.logged != "" {
			c.response["id"] = ids.logged
		}
		c.log(ctx, err)
	}
	var failure error
	reader := sse.NewReader(resp.Body)
	for {
		ev, err := reader.Next()
		if err != nil {
			if !ended && (!errors.Is(err, io.EOF) || !c.completionStart.IsZero()) {
				// a stream asked for from its end on has no event
				failure = storedCut(ctx, c.deployment.Provider, err)
			}
			break
		}
		if c.completionStart.IsZero() {
			c.completionStart = time.Now()
		}
		raw, data := ids.rewrite(ev)
		c.giveEvent(ctx, data)
		assembler.Add(data)
		seen.see(string(data))
		if f := inBandFailure(hook.CallTypeResponses, string(c.deployment.Provider), data); f != nil {
			ended, failure = true, storedFailure(f, data)
		} else if isTerminal(data) {
			ended = true
		}
		if _, err := w.Write(raw); err != nil {
			log(&clientGone{err})
			return
		}
		w.Flush()
	}
	if !ended && failure != nil && !contextCanceled(ctx) {
		if r, ok := assembler.Response()["model"].(string); ok {
			seen.model = r
		}
		status, message := failureOf(failure)
		_, _ = w.Write(seen.failure(status, message, "").Raw)
		w.Flush()
	}
	log(failure)
}

// isTerminal is whether an event of a Responses stream is its last.
func isTerminal(data []byte) bool {
	var ev struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(data, &ev) == nil && (ev.Type == "response.completed" || ev.Type == "response.incomplete" || ev.Type == "response.failed")
}

// storedCut is the failure of a stored response's stream that ended with err before the response's last event:
// httpx's, reading the stream, as LiteLLM logs it, or its own of a stream that just ends.
func storedCut(ctx context.Context, p llm.Provider, err error) error {
	if errors.Is(err, io.EOF) {
		return &hook.ServiceError{Service: string(p), StatusCode: http.StatusInternalServerError, Class: "APIConnectionError",
			Message: string(p) + " closed the responses stream before any terminal event (response.completed, response.incomplete or response.failed)"}
	}
	if re, ok := errors.AsType[*llm.ReadError](err); ok && !contextCanceled(ctx) {
		return readFailure(string(p), re)
	}
	return unreachable(ctx, p, err)
}

// storedFailure is f, which the event data of a stored response's stream tells of, as it is logged: with the
// provider's code for the failure of the response, as the router's for an error of the stream.
func storedFailure(f error, data []byte) error {
	svc, ok := errors.AsType[*hook.ServiceError](f)
	if !ok {
		return f
	}
	if isTerminal(data) {
		svc.Class, svc.Code = llm.StatusClass(svc.StatusCode), inBandCode(data)
	} else {
		svc.Class = "MidStreamFallbackError"
	}
	return svc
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
// and nothing is logged: no model answers.
func (s *Proxy) CountTokens(ctx context.Context, in CallInput, w Sink) error {
	c := &call{s: s, in: in, req: &hook.Request{CallType: in.CallType, Route: in.Route, Headers: in.Header, Auth: in.Auth, CallID: ids.UUID()}}
	// the call has an id as any other, but a body that is no JSON object (see fail)
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	err := c.parse()
	if c.unreadable {
		w.Header().Del("x-litellm-call-id")
		return err
	}
	if err := c.authorizeGrants(w); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	if c.deployments().Unserved(c.req.Model) {
		return router.NotServed(c.req.Model)
	}
	if err := c.use(c.deployment); err != nil {
		return err
	}
	if c.bridge != nil {
		return badRequest(fmt.Sprintf("model=%s is an %s deployment, which cannot count tokens of a Messages request", c.req.Model, c.deployment.Provider))
	}
	if err := c.authorize(ctx); err != nil {
		return err
	}
	body, err := c.upstreamBody(ctx, nil)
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
