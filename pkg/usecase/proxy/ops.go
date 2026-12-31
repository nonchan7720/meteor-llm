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
	"slices"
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
	Suffix string
	Query  string
	// Body is the request's body, if any: it may set what the router does (num_retries, fallbacks, ...).
	Body        []byte
	Route       string
	Header      http.Header
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// ResponsesOp forwards a call on a stored response to the deployment that made it, through the router: its failures
// count as those of any call do, and it goes on to the fallbacks of the deployment.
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
		if !c.unreadable {
			// LiteLLM tells a breakdown of zeros, whatever failed
			setHeaders(w.Header(), cost.StreamHeaders())
		}
		return c.fail(ctx, w, err)
	}
	return nil
}

func (c *call) op(ctx context.Context, in OpInput, w Sink) error {
	addressed, err := c.s.responseIDs.Authorize(in.ResponseID, in.Auth)
	if err != nil {
		return err
	}
	c.addressed = addressed
	original := llm.OriginalResponseID(addressed.ID)
	if !pathSegment(original) {
		return badRequest(fmt.Sprintf("%q is not the id of a response", original))
	}
	dep, err := c.s.responseDeployment(addressed.ID)
	if err != nil {
		return err
	}
	c.deployment = dep
	// the id of the deployment is the model group of the call, as LiteLLM's router has it
	c.req.Model = dep.ID
	if err := c.parseOp(in.Body); err != nil {
		return err
	}
	call, err := c.routerCall(ctx)
	if err != nil {
		return err
	}
	call.Named, call.InputTokens = &dep, nil
	w.Header().Set("x-litellm-model-id", dep.ID)
	var answer opAnswer
	res, err := c.router().Run(ctx, call, func(ctx context.Context, d llm.Deployment, _ map[string]any) error {
		at, _ := router.AttemptingOf(ctx)
		c.deployment, c.endpoint, c.opGroup, c.completionStart = d, "", at.Result.Group, time.Time{}
		w.Header().Set("x-litellm-model-id", d.ID)
		var err error
		if answer, err = c.attemptOp(ctx, in, original); err != nil && !router.IsFinal(err) {
			c.logAttempt(ctx, err)
		}
		return err
	})
	if err != nil {
		if _, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
			w.Header().Del("x-litellm-model-id")
		}
		tellRetryAfter(w, err)
		return err
	}
	defer res.Done(router.Outcome{})
	defer func() { _ = answer.resp.Body.Close() }()
	c.served = true
	if res.Fallbacks > 0 {
		c.servedGroup = res.Group
	}
	c.routed(w, res)
	if answer.stream {
		c.opStream(ctx, w, answer.resp, res)
		return nil
	}
	raw := answer.raw
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	var logged string
	if dec.Decode(&body) == nil && body != nil {
		res.Done(c.answered(body))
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
	c.writeHeader(ctx, w, answer.resp.Header, body, answer.resp.StatusCode)
	_, _ = w.Write(raw)
	if logged != "" {
		body["id"] = logged
	}
	c.logSuccess(ctx)
	return nil
}

// parseOp reads the body of the call, which may have none: what it asks of the router. Nothing else in it is used.
func (c *call) parseOp(raw []byte) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	body, ok := decodeBody(raw)
	if !ok {
		c.unreadable = true
		return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyException", Param: "request_body",
			Detail: "Invalid JSON payload: the request body must be a JSON object"}
	}
	maps.DeleteFunc(body, func(k string, _ any) bool { return !slices.Contains(routerFields, k) })
	c.req.Body = body
	return nil
}

// opAnswer is the provider's answer to a call on a stored response: its body raw, or the stream that resp is.
type opAnswer struct {
	resp   *llm.UpstreamResponse
	raw    []byte
	stream bool
}

// storedGetTimeout bounds the wait for a response read whole, whatever the timeout of its deployment: LiteLLM's
// HTTP client's own.
const storedGetTimeout = 600 * time.Second

// attemptOp sends the call to c.deployment, on the response original is the provider's id of.
func (c *call) attemptOp(ctx context.Context, in OpInput, original string) (opAnswer, error) {
	d := c.deployment
	c.opUnsent = true
	if !d.StoresResponses() {
		// a fallback: it cannot have the response
		return opAnswer{}, router.Unsent(&hook.HTTPError{StatusCode: http.StatusNotFound,
			Detail: fmt.Sprintf("the %s deployment %s stores no responses", d.Provider, d.ID)})
	}
	query, stream, err := opQuery(in.CallType, in.Query, c.dropsParams())
	if err != nil {
		return opAnswer{}, router.Unsent(err)
	}
	c.opUnsent = false
	path := "/" + original + in.Suffix
	req := llm.UpstreamRequest{
		Deployment: d,
		Method:     in.Method,
		Path:       "/responses" + path,
		Query:      query,
		Header:     forwardHeaders(d.API(in.CallType), in.Header),
		Stream:     stream,
	}
	if d.Provider != llm.ProviderAzure || in.CallType == hook.CallTypeDeleteResponses || in.CallType == hook.CallTypeCancelResponses {
		// LiteLLM has none on what it reads from Azure
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case in.CallType == hook.CallTypeCancelResponses:
		req.Body = []byte("{}")
	case in.CallType == hook.CallTypeGetResponses && !stream:
		req.Deployment.Timeout = storedGetTimeout
	}
	resp, err := c.gatewaySend(ctx, req)
	if err != nil {
		return opAnswer{}, c.opUnanswered(err, stream)
	}
	c.endpoint = resp.URL
	if in.CallType != hook.CallTypeCancelResponses {
		// logged as the API it is of, as LiteLLM logs it
		c.endpoint = strings.Replace(resp.URL, path, "", 1)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		err := c.providerError(resp)
		if resp.StatusCode == http.StatusNotFound {
			// the deployment does not have the response, which says nothing of its health
			return opAnswer{}, router.Uncounted(err)
		}
		return opAnswer{}, err
	}
	if in.CallType == hook.CallTypeGetResponses && hasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return opAnswer{resp: resp, stream: true}, nil
	}
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	if err != nil {
		_ = resp.Body.Close()
		return opAnswer{}, c.opUnanswered(unreachable(ctx, d.Provider, err), stream)
	}
	return opAnswer{resp: resp, raw: raw}, nil
}

// opUnanswered is err, the failure of a call its provider did not answer, as LiteLLM's calls on a stored response
// raise it: an InternalServerError, but for the timeout of a cancellation or a stream, which is a Timeout.
func (c *call) opUnanswered(err error, stream bool) error {
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok {
		return err
	}
	timedOut := svc.StatusCode == http.StatusRequestTimeout
	if timedOut && !stream && c.in.CallType != hook.CallTypeCancelResponses || svc.Class == "APIConnectionError" {
		svc.StatusCode, svc.Class = http.StatusInternalServerError, "InternalServerError"
	}
	return err
}

// pathSegment is whether id can only be one segment of a URL's path, wherever on the way to the provider's API the
// path is unescaped or its dots resolved. More would reach another API of the provider's with the deployment's key.
func pathSegment(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\?#%`) && !strings.ContainsFunc(id, unicode.IsControl)
}

// opStream relays the events of a response read as a stream (GET /v1/responses/{id}?stream=true), each
// with the id the client gets for it. A stream that breaks off, or that tells of a response that failed, is
// logged as a failure, but does not count as the deployment's: another could not go on with it.
func (c *call) opStream(ctx context.Context, w Sink, resp *llm.UpstreamResponse, res router.Result) {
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
		if ended {
			res.Done(c.answered(c.responsesAnswer()))
		}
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
