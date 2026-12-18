package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// proxyOnlyFields are the request fields for the proxy, never sent upstream.
var proxyOnlyFields = []string{"guardrails", "litellm_metadata", "drop_params"}

// maxErrorBody is the most of a provider's error response that is read.
const maxErrorBody = 1 << 20

// call is one call going through the proxy.
type call struct {
	s          *Proxy
	in         CallInput
	req        *hook.Request
	deployment llm.Deployment
	// bridge translates the call for a deployment of the other API; nil when none is needed.
	bridge *bridge
	// betas are the beta headers the translated request needs.
	betas []string
	// completionStart is when the first byte of the response arrived.
	completionStart time.Time
	// response is the response as it is logged.
	response map[string]any
	// endpoint is the URL the call was sent to, when the gateway said.
	endpoint string
	// refused is set when the proxy refused the call before running it: it was sent nowhere.
	refused bool
}

func (s *Proxy) newCall(in CallInput) *call {
	return &call{s: s, in: in, req: &hook.Request{
		CallType:  in.CallType,
		Route:     in.Route,
		Headers:   in.Header,
		CallID:    ids.UUID(),
		Auth:      in.Auth,
		StartTime: time.Now(),
	}}
}

// Create proxies a create call (POST /v1/responses, POST /v1/messages) and writes the response to w.
// An error returned is for the caller to write; nothing was written to w then except headers.
func (s *Proxy) Create(ctx context.Context, in CallInput, w Sink) error {
	c := s.newCall(in)
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	err := c.run(ctx, w)
	if err != nil {
		return c.fail(ctx, w, err)
	}
	return nil
}

// Refuse ends a call the proxy refused before running it (its key did not authenticate): the
// failure hooks run and the failure is logged, as LiteLLM's post_call_failure_hook does. It returns
// the error for the caller to write.
func (s *Proxy) Refuse(ctx context.Context, in CallInput, w Sink, refusal error) error {
	c := s.newCall(in)
	c.refused = true
	// the body names the model the log is for; a body that does not is logged as it is
	_ = c.parse()
	return c.fail(ctx, w, refusal)
}

func (c *call) run(ctx context.Context, w Sink) error {
	if err := c.parse(); err != nil {
		return err
	}
	w.Header().Set("x-litellm-model-id", c.deployment.ID)

	if err := c.preCall(ctx); err != nil {
		return c.blockOr(ctx, w, err)
	}
	upstreamBody, err := c.upstreamBody()
	if err != nil {
		return err
	}
	resp, err := c.send(ctx, upstreamBody)
	if err != nil {
		// a during_call passthrough guardrail is answered as a pre_call one is
		return c.blockOr(ctx, w, err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.endpoint = resp.URL
	if resp.StatusCode >= http.StatusBadRequest {
		return c.providerError(resp)
	}
	if c.req.Stream && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return c.stream(ctx, w, resp)
	}
	return c.complete(ctx, w, resp)
}

// parse reads the body and picks the deployment.
func (c *call) parse() error {
	dec := json.NewDecoder(bytes.NewReader(c.in.Body))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		return badRequest("invalid JSON body: the request body must be a JSON object")
	}
	c.req.Body = body
	model, _ := body["model"].(string)
	if model == "" {
		return badRequest("model is required")
	}
	c.req.Model = model
	c.req.Stream = body["stream"] == true
	c.req.Metadata = map[string]any{}
	if m, ok := body["litellm_metadata"].(map[string]any); ok {
		maps.Copy(c.req.Metadata, m)
	}
	if g, ok := body["guardrails"]; ok {
		c.req.Metadata["guardrails"] = g
	}

	dep, ok := c.s.deployments.Find(model)
	if !ok {
		return badRequest(fmt.Sprintf("Invalid model name passed in model=%s. Call `/v1/models` to view available models for your key.", model))
	}
	if prev, ok := body["previous_response_id"].(string); ok && c.in.CallType == hook.CallTypeResponses {
		// the response id names the deployment that holds the conversation: the call stays on it
		// when it is in the model group asked for, as LiteLLM's router pins it
		if d, ok := llm.DecodeResponseID(prev); ok {
			if pinned, ok := c.s.deployments.FindByID(d.ModelID); ok && pinned.ModelName == model {
				dep = pinned
			}
			body["previous_response_id"] = d.ResponseID
		}
	}
	if !dep.Serves(c.in.CallType) {
		return badRequest(fmt.Sprintf("model=%s is a %s deployment of %s: %s on it is not served by this proxy, "+
			"which sends Bedrock the Messages API (InvokeModel for Claude) and the models LiteLLM reaches through Converse",
			model, dep.Provider, dep.UpstreamModel, c.in.Route))
	}
	b, ok := bridgeFor(c.in.CallType, dep.API(c.in.CallType))
	if !ok {
		return badRequest(fmt.Sprintf("model=%s is an %s deployment; %s cannot be served by it", model, dep.Provider, c.in.Route))
	}
	c.bridge = b
	c.deployment = dep
	return nil
}

// preCall runs the pre_call guardrails, then the callbacks' pre-call hooks.
func (c *call) preCall(ctx context.Context) error {
	for _, g := range c.s.guardrailsFor(c.req, guardrail.PreCall) {
		if err := apiformat.GuardRequest(ctx, g, c.req, guardrail.PreCall); err != nil {
			return err
		}
	}
	for _, h := range callback.HooksOf[hook.PreCallHook](c.s.callbacks) {
		if err := h.PreCall(ctx, c.req); err != nil {
			return err
		}
	}
	return nil
}

// dropsParams is whether the call is sent without the parameters the provider has no equivalent
// for, instead of being refused.
func (c *call) dropsParams() bool {
	var requested *bool
	if v, ok := c.req.Body["drop_params"]; ok {
		on, _ := llm.ParseFlag(v)
		requested = &on
	}
	return c.deployment.DropParams.For(requested, llm.IsCodingAgent(c.in.Header.Get("User-Agent")))
}

// upstreamBody is the request as the provider gets it.
func (c *call) upstreamBody() ([]byte, error) {
	body := maps.Clone(c.req.Body)
	for _, k := range proxyOnlyFields {
		delete(body, k)
	}
	body["model"] = c.deployment.UpstreamModel
	if c.bridge != nil {
		translated, err := c.bridge.request(body, c.deployment.UpstreamModel, translate.RequestOptions{DropParams: c.dropsParams()})
		if err != nil {
			return nil, err
		}
		body = translated
		if c.bridge.betas != nil {
			c.betas = c.bridge.betas(body)
		}
		if c.req.Stream {
			body["stream"] = true
		}
	}
	return json.Marshal(body)
}

type upstreamResult struct {
	resp *llm.UpstreamResponse
	err  error
}

// send calls the provider while the during_call guardrails and moderation hooks run; a rejection
// cancels the call.
func (c *call) send(ctx context.Context, body []byte) (*llm.UpstreamResponse, error) {
	upstreamReq := llm.UpstreamRequest{
		Deployment: c.deployment,
		Method:     http.MethodPost,
		Path:       c.upstreamPath(),
		Header:     withBetas(forwardHeaders(c.deployment.API(c.in.CallType), c.in.Header), c.betas),
		Body:       body,
		Stream:     c.req.Stream,
		DropParams: c.dropsParams(),
	}
	moderations := c.moderations()
	if len(moderations) == 0 {
		return c.gatewaySend(ctx, upstreamReq)
	}
	// The call is canceled when a check rejects it; else when its response is closed, so a stream is
	// read to its end after the checks are done.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan upstreamResult, 1)
	go func() {
		resp, err := c.gatewaySend(ctx, upstreamReq)
		done <- upstreamResult{resp, err}
	}()
	for _, m := range moderations {
		if err := m(ctx); err != nil {
			cancel()
			if r := <-done; r.resp != nil {
				_ = r.resp.Body.Close()
			}
			return nil, err
		}
	}
	r := <-done
	if r.err != nil {
		cancel()
		return nil, r.err
	}
	r.resp.Body = &cancelOnClose{ReadCloser: r.resp.Body, cancel: cancel}
	return r.resp, nil
}

// cancelOnClose is a response body that cancels its call once closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// moderations are the during_call checks.
func (c *call) moderations() []func(context.Context) error {
	var out []func(context.Context) error
	for _, g := range c.s.guardrailsFor(c.req, guardrail.DuringCall) {
		out = append(out, func(ctx context.Context) error {
			return apiformat.GuardRequest(ctx, g, c.req, guardrail.DuringCall)
		})
	}
	for _, h := range callback.HooksOf[hook.ModerationHook](c.s.callbacks) {
		out = append(out, func(ctx context.Context) error { return h.Moderation(ctx, c.req) })
	}
	return out
}

func (c *call) gatewaySend(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	resp, err := c.s.gateway.Send(ctx, req)
	if err == nil {
		return resp, nil
	}
	return nil, unreachable(ctx, c.deployment.Provider, err)
}

// unreachable is the error of a provider that did not answer; a request the gateway refused to send
// (a *hook.HTTPError) reaches the client as it is.
func unreachable(ctx context.Context, p llm.Provider, err error) error {
	if _, ok := errors.AsType[*hook.HTTPError](err); ok {
		return err
	}
	switch {
	case contextCanceled(ctx) && !errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return &hook.ServiceError{Service: string(p), StatusCode: http.StatusRequestTimeout, Message: "Request timed out: " + err.Error()}
	default:
		return &hook.ServiceError{Service: string(p), StatusCode: http.StatusInternalServerError, Message: "Connection error: " + err.Error()}
	}
}

// upstreamPath is the path of the API the deployment serves.
func (c *call) upstreamPath() string {
	if c.bridge != nil {
		return c.bridge.path
	}
	return upstreamPath(c.in.CallType)
}

func upstreamPath(ct hook.CallType) string {
	switch ct {
	case hook.CallTypeAnthropicMessages:
		return "/v1/messages"
	case hook.CallTypeAnthropicCountTokens:
		return "/v1/messages/count_tokens"
	default:
		return "/responses"
	}
}

// providerError is the provider's error response, passed to the client as it is.
func providerError(p llm.Provider, resp *llm.UpstreamResponse) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return &hook.ServiceError{
		Service:    string(p),
		StatusCode: resp.StatusCode,
		Message:    errorMessage(body),
		Body:       body,
		Header:     clientHeaders(resp.Header),
	}
}

// providerError is the deployment's error response. Through a bridge its body is in the other API's
// format, so only its status and message reach the client, in the client's format.
func (c *call) providerError(resp *llm.UpstreamResponse) error {
	err := providerError(c.deployment.Provider, resp)
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && c.bridge != nil {
		if c.bridge.upstreamError != nil {
			svc.StatusCode, svc.Class, svc.Message = c.bridge.upstreamError(svc.StatusCode, strings.TrimSpace(string(svc.Body)))
		}
		svc.Body = nil
	}
	return err
}

// errorMessage is the message of a provider's error body (OpenAI's and Anthropic's
// {"error":{"message"}}), else the body.
func errorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return strings.TrimSpace(string(body))
}

// complete handles a response that is not streamed.
func (c *call) complete(ctx context.Context, w Sink, resp *llm.UpstreamResponse) error {
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	if err != nil {
		return unreachable(ctx, c.deployment.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if dec.Decode(&body) != nil || body == nil {
		// not a JSON object: nothing to check or rewrite
		c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
		_, _ = w.Write(raw)
		c.logSuccess(ctx)
		return nil
	}
	changed := false
	if c.bridge != nil {
		if body, err = c.bridge.response(body, c.req.Body, c.req.Model, c.deployment.UpstreamModel); err != nil {
			return err
		}
		changed = true
	}
	c.response = body
	changed = c.encodeResponseID(body) || changed

	postCall := c.s.guardrailsFor(c.req, guardrail.PostCall)
	for _, g := range postCall {
		if err := apiformat.GuardResponse(ctx, g, c.req, body, guardrail.PostCall); err != nil {
			return c.blockOr(ctx, w, err)
		}
	}
	hooks := callback.HooksOf[hook.PostCallSuccessHook](c.s.callbacks)
	for _, h := range hooks {
		if err := h.PostCallSuccess(ctx, c.req, body); err != nil {
			return c.blockOr(ctx, w, err)
		}
	}
	if changed || len(postCall) > 0 || len(hooks) > 0 {
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	c.writeHeader(ctx, w, resp.Header, body, http.StatusOK)
	_, _ = w.Write(raw)
	c.logSuccess(ctx)
	return nil
}

// encodeResponseID replaces the provider's response id with one that names the deployment.
func (c *call) encodeResponseID(body map[string]any) bool {
	if c.in.CallType != hook.CallTypeResponses {
		return false
	}
	id, ok := body["id"].(string)
	if !ok || id == "" {
		return false
	}
	body["id"] = c.responseID(id)
	return true
}

func (c *call) responseID(providerID string) string {
	return llm.EncodeResponseID(string(c.deployment.Provider), c.deployment.ID, providerID)
}

// blockOr answers a guardrail's ModifyResponseError with the block reply; other errors are returned.
func (c *call) blockOr(ctx context.Context, w Sink, err error) error {
	block, ok := errors.AsType[*hook.ModifyResponseError](err)
	if !ok {
		return err
	}
	if block.OriginalResponse == nil {
		block.OriginalResponse = c.response
	}
	if block.Model == "" {
		block.Model = c.req.Model
	}
	// the failure hooks see the block as LiteLLM's do; the reply is the block's whatever they return
	_ = c.failureHooks(ctx, err)
	resp := apiformat.BlockResponse(c.in.CallType, block)
	c.response = resp
	if c.req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		c.writeHeader(ctx, w, nil, resp, http.StatusOK)
		_, _ = w.Write(apiformat.BlockStream(c.in.CallType, resp))
	} else {
		out, mErr := json.Marshal(resp)
		if mErr != nil {
			return mErr
		}
		w.Header().Set("Content-Type", "application/json")
		c.writeHeader(ctx, w, nil, resp, http.StatusOK)
		_, _ = w.Write(out)
	}
	w.Flush()
	c.logSuccess(ctx)
	return nil
}

// writeHeader sends the status with the provider's headers and the hooks' headers.
func (c *call) writeHeader(ctx context.Context, w Sink, upstream http.Header, resp map[string]any, status int) {
	maps.Copy(w.Header(), clientHeaders(upstream))
	c.hookHeaders(ctx, w, resp)
	w.WriteHeader(status)
}

func (c *call) hookHeaders(ctx context.Context, w Sink, resp map[string]any) {
	for _, h := range callback.HooksOf[hook.ResponseHeadersHook](c.s.callbacks) {
		for k, v := range h.ResponseHeaders(ctx, c.req, resp) {
			w.Header().Set(k, v)
		}
	}
}

// fail runs the failure hooks, logs the failure and returns the error for the client.
func (c *call) fail(ctx context.Context, w Sink, err error) error {
	out := c.failureHooks(ctx, err)
	c.hookHeaders(ctx, w, nil)
	c.log(ctx, err)
	return out
}

// failureHooks runs the failure hooks and returns the error for the client: err, or the first
// replacement a hook returns.
func (c *call) failureHooks(ctx context.Context, err error) error {
	for _, h := range callback.HooksOf[hook.PostCallFailureHook](c.s.callbacks) {
		if replaced := h.PostCallFailure(ctx, c.req, err); replaced != nil {
			return replaced
		}
	}
	return err
}

func (c *call) logSuccess(ctx context.Context) {
	c.log(ctx, nil)
}

func (c *call) log(ctx context.Context, err error) {
	end := time.Now()
	ev := &callback.LogEvent{Request: c.req, Response: c.response, Err: err, StartTime: c.req.StartTime, EndTime: end}
	ev.Payload = callback.NewPayload(callback.PayloadInput{
		Request:             c.req,
		Response:            c.response,
		Err:                 err,
		StartTime:           c.req.StartTime,
		EndTime:             end,
		CompletionStartTime: c.completionStart,
		Provider:            string(c.deployment.Provider),
		APIBase:             c.apiBase(),
		UpstreamModel:       c.deployment.UpstreamModel,
		ModelID:             c.deployment.ID,
		RequesterIP:         c.in.RequesterIP,
	})
	if err != nil {
		c.s.callbacks.LogFailure(ctx, ev)
		return
	}
	c.s.callbacks.LogSuccess(ctx, ev)
}

// apiBase is where the call was sent, for the log: none when it was refused.
func (c *call) apiBase() string {
	if c.refused {
		return ""
	}
	return cmp.Or(c.endpoint, c.deployment.APIBase)
}

func badRequest(msg string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: msg}
}

// hopByHop are headers of one connection, never passed on.
var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Content-Length": true, "Content-Encoding": true, "Set-Cookie": true,
}

// passedHeaders are provider headers the client gets as they are.
var passedHeaders = []string{"Content-Type", "Retry-After", "Request-Id", "X-Request-Id"}

// clientHeaders are the provider's response headers as the client gets them (LiteLLM's): every one
// as llm_provider-<name>, the content type, request ids, retry-after and rate limits as they are.
func clientHeaders(upstream http.Header) http.Header {
	out := http.Header{}
	for k, vs := range upstream {
		if hopByHop[k] {
			continue
		}
		out[http.CanonicalHeaderKey("llm_provider-"+k)] = vs
		lower := strings.ToLower(k)
		if strings.HasPrefix(lower, "x-ratelimit-") || strings.HasPrefix(lower, "anthropic-ratelimit-") {
			out[k] = vs
		}
	}
	for _, k := range passedHeaders {
		if vs := upstream.Values(k); len(vs) > 0 {
			out[k] = vs
		}
	}
	return out
}
