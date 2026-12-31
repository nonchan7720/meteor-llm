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
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicbeta"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azureresponses"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesparams"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// proxyOnlyFields are the request fields for the proxy, never sent upstream.
var proxyOnlyFields = append([]string{"guardrails", "litellm_metadata", "drop_params", "cache"}, routerFields...)

// routerFields are the request fields for the router.
var routerFields = []string{
	"num_retries", "fallbacks", "max_fallbacks", "disable_fallbacks", "context_window_fallbacks",
	"content_policy_fallbacks", "mock_testing_fallbacks", "cooldown_time", "routing_strategy",
}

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
	// beta is the anthropic-beta header the request is sent with, on a provider that takes one.
	beta string
	// threadBeta is the anthropic-beta header of the message the call continues a thread from (see
	// checkThread).
	threadBeta string
	// streamSettled is set once the first event of the stream said which message it is, if any
	streamSettled bool
	// completionStart is when the first byte of the response arrived.
	completionStart time.Time
	// response is the response as it is logged.
	response map[string]any
	// endpoint is the URL the call was sent to, when the gateway said.
	endpoint string
	// sent is what the gateway made of the request last sent, where it translates it itself
	sent *llm.Sent
	// mapped is a call as LiteLLM logs it once it mapped its parameters for the deployment (see logsParams);
	// nil if it logs the client's, less what the gateway changes
	mapped map[string]any
	// refused is set when the proxy refused the call before running it: it was sent nowhere.
	refused bool
	// pinned is the deployment the call must stay on (the one holding its previous response).
	pinned string
	// holder is the deployment holding the call's previous response, in whatever model group: an auto
	// router's call stays on it when it is routed to that group
	holder *llm.Deployment
	// done ends the call on the deployment the router picked (see router.Result.Done).
	done func(router.Outcome)
	// plain is the response of an attempt that served the call without a stream.
	plain *llm.UpstreamResponse
	// stream is the client's stream of a streamed call.
	stream *clientStream
	// continuation is a Responses call being continued on fallbacks once its stream was cut after
	// text, and continued the request (in the client's API) last sent for it.
	continuation *midstream.Continuation
	continued    map[string]any
	// servedGroup is the group of the fallback that served the call (or continued its stream last).
	servedGroup string
	// translated is the request last sent to a provider of the other API.
	translated map[string]any
	// stored: the call is one on a stored response (see ResponsesOp), which generates nothing
	stored bool
	// failureLogged is set once a failure of the call was logged, attemptLogged once an attempt's
	// failure before its stream was, ended once the call's end was logged with its last stream's
	// failure; served once an attempt served the call
	failureLogged, attemptLogged, ended, served bool
	// unreadable is set when the body is no JSON object, unknownModel when it names no model of the
	// proxy's: the call is refused before a deployment is asked
	unreadable, unknownModel bool
	// counted is the usage logged with the call's failure, when its stream counted it
	counted *callback.CountedUsage
	// reportedTotal is the total of tokens the upstream reported for a translated response (0: none)
	reportedTotal int
	// chatUsage is the usage of the Chat Completions response a Messages call was translated from, if the
	// bridge tells it: LiteLLM logs it in place of the translated one
	chatUsage map[string]any
	// answeredModel is the model the upstream's translated response named, if the bridge tells it
	answeredModel string
	// builtInTools are the built-in tools the client's request asks for, whatever is sent of them
	builtInTools callback.BuiltInToolsParams
	// loggedModel, if set, is the model the logged response names in place of response's (see
	// loggedResponseModel)
	loggedModel string
	// billStamped is set once the usage chunk of a Chat Completions stream carries the bill
	// (stampCost); upstreamCost is the cost the provider stated there before, if any, which is what
	// the call is priced by from then on
	billStamped  bool
	upstreamCost any
	// localJev is what the call's LocalJev attempts used and cost
	localJev localJevSpend
	// scopes are what the call's cost counts against; costed is set once its log was priced, charged
	// once its cost was counted against them
	scopes  []spend.Scope
	costed  bool
	charged bool
	// whole is set while response is the whole answer of the provider, which bills it
	whole bool
	// cache is what the call does with the response cache
	cache cacheCall
	// streamFailed: a stream of the call failed. LiteLLM logs the failures from then on with the
	// breakdown of what the stream used, which its logging object has from the stream
	streamFailed bool
	// sys is what a System One call carries; nil for any other call
	sys *systemOne
	// internal: the call is part of another, a LocalJev call's chat call, which logs and bills it
	internal bool
	// classifies is the call an auto router's classifier call is made for, classifier that router;
	// nil for any other call
	classifies *call
	classifier *autoRouter
	question   *complexityrouter.Question
	// routedGroup is the model group an auto router routed the call to ("" for none); returnsRaw is
	// whether that router answers with the routed model's own name (see rawModelName)
	routedGroup string
	returnsRaw  bool
	// limits are the output limits the client sent with a call an auto router routed (nil for any
	// other call), which its fallbacks get back; recovering is set once a stream of the call failed
	// that LiteLLM's router goes on from without giving them back (see reroute)
	limits     map[string]any
	recovering bool
	// group is the model group the last attempt is logged in (see router.Result); asked is the last
	// deployment of the model group asked for that was tried, as opposed to its fallbacks'
	group string
	asked *llm.Deployment
	// hopParams are the parameters the fallback of the last attempt sets over the request's
	hopParams map[string]any
}

func (s *Proxy) newCall(in CallInput) *call {
	c := &call{s: s, in: in, req: &hook.Request{
		CallType:  in.CallType,
		Route:     in.Route,
		Headers:   in.Header,
		Host:      in.Host,
		CallID:    ids.UUID(),
		Auth:      in.Auth,
		StartTime: time.Now(),
	}}
	if in.CallType == hook.CallTypeSystemOne {
		c.sys = &systemOne{}
	}
	return c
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
		if c.unreadable || c.sys != nil && c.sys.silent {
			return err
		}
		// LiteLLM's hooks run before it looks the model up and what the call misses
		return cmp.Or(c.checkThread(ctx), err)
	}
	if c.sys == nil {
		// a System One call names its deployment once it is prepared for it
		w.Header().Set("x-litellm-model-id", c.deployment.ID)
	}
	// an auto router's classifier call runs none of the checks: the call it is made for passed them
	if c.classifies == nil {
		if err := c.budget(ctx); err != nil {
			return err
		}
		if err := c.preCall(ctx); err != nil {
			return c.blockOr(ctx, w, err)
		}
		if err := c.autoRoute(ctx, w); err != nil {
			return err
		}
		if served, err := c.lookUp(ctx, w); served {
			return err
		}
	}
	if c.sys == nil {
		router.ClearStamps(c.req.Metadata)
	}
	call, err := c.routerCall()
	if err != nil {
		return err
	}
	if c.routable() {
		call.Route = func(ctx context.Context, group string) (string, error) { return c.reroute(ctx, w.Header(), group) }
	}
	cs := c.newClientStream(w)
	c.stream = cs
	res, err := c.router().Run(ctx, call, c.attemptStream)
	if err != nil {
		if ce, ok := errors.AsType[*cutError](err); ok && !ce.hop.unread {
			if handled, err := cs.failedBeforeOutput(ctx, ce); handled {
				return err
			}
		}
		if cs.started {
			// a keepalive started the response: it ends with the failure
			cs.failStarted(ctx, err)
			return nil
		}
		if _, ok := errors.AsType[*streamStartFailure](err); ok {
			cs.attempted(cs.fallbacks)
		}
		// (LiteLLM's Messages API answers without it)
		if nd, ok := errors.AsType[*router.NoDeploymentsError](err); ok && c.in.CallType != hook.CallTypeAnthropicMessages {
			w.Header().Set("retry-after", strconv.Itoa(nd.RetryAfter))
		}
		// LiteLLM raises its rate limits as a provider's 429, whose retry-after the client gets
		// as a provider header
		if le, ok := errors.AsType[*router.LimitError](err); ok && le.RetryAfterHeader() != "" {
			w.Header().Set("llm_provider-retry-after", le.RetryAfterHeader())
		}
		// a during_call passthrough guardrail is answered as a pre_call one is
		return c.blockOr(ctx, w, err)
	}
	// the call is in flight on the deployment until its response is read: a stream to its end
	c.done = res.Done
	c.served = true
	if res.Fallbacks > 0 {
		c.servedGroup = res.Group
	}
	defer res.Done(router.Outcome{})
	if cs.opened != nil {
		return cs.run(ctx, res)
	}
	c.routed(w, res)
	resp := c.plain
	defer func() { _ = resp.Body.Close() }()
	c.endpoint = resp.URL
	return c.complete(ctx, w, resp)
}

// attemptStream sends the call to the deployment the router picked (see attempt). A stream is read
// until it sends output while a retry or a fallback could take over; its failure before then is
// the attempt's.
func (c *call) attemptStream(ctx context.Context, d llm.Deployment, params map[string]any) (err error) {
	if c.continuation == nil {
		// LiteLLM's router logs an attempt that fails as it fails (a continuation's, the cut)
		defer func() {
			// a verdict on the call (a during_call guardrail's) is the call's to log
			if err != nil && !router.IsFinal(err) {
				c.logAttempt(ctx, err)
			}
		}()
	}
	at, _ := router.AttemptingOf(ctx)
	c.stream.try(at)
	defer func() { c.recovering = c.recovering || c.recovers(err) }()
	c.group, c.hopParams = at.Result.Group, params
	if at.Result.Fallbacks == 0 {
		c.asked = &d
	}
	resp, err := c.attempt(ctx, d, params)
	if err != nil {
		return err
	}
	c.endpoint = resp.URL
	if !c.streamed(resp) {
		if c.continuation != nil {
			// a response that is not a stream cannot continue one
			_ = resp.Body.Close()
			return &notStreamed{d.Provider}
		}
		c.plain = resp
		return nil
	}
	h := c.stream.open(resp, at)
	if err := h.beforeOutput(ctx); err != nil {
		return err
	}
	c.stream.opened = h
	return nil
}

// attempt sends the call to the deployment the router picked; params are what a fallback hop
// overrides. A provider's error response is returned as an error, for the router to retry.
func (c *call) attempt(ctx context.Context, d llm.Deployment, params map[string]any) (*llm.UpstreamResponse, error) {
	// a deployment that cannot take the request was not called: its health is not at stake
	if err := c.useWith(d, params); err != nil {
		return nil, router.Unsent(err)
	}
	c.beta = ""
	if d.Provider == llm.ProviderLocalJev {
		// the call's own checks run while its chat calls answer it (they run none of their own). Their
		// providers bill them whether the client waits or not, so they are read to the end to count
		// what they cost; a refusal of the checks cancels them.
		lctx := context.WithoutCancel(ctx)
		if c.classifies != nil {
			// an auto router's classifier gives up on its call when it times out or the request ends
			lctx = ctx
		}
		return c.moderated(lctx, func(ctx context.Context) (*llm.UpstreamResponse, error) {
			return c.decideLocally(ctx, d)
		})
	}
	body, err := c.upstreamBody(params)
	if err != nil {
		return nil, router.Unsent(err)
	}
	// the provider answers the call, and bills it, whether the client waits or not: its answer is read
	// to the end to count what it cost. A LocalJev call's chat call ends with that call instead, which
	// its moderation hooks cancel when they refuse it.
	sendCtx := context.WithoutCancel(ctx)
	if c.internal || c.classifies != nil {
		// an auto router's classifier gives up on its call when it times out
		sendCtx = ctx
	}
	resp, err := c.send(sendCtx, body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		c.endpoint = resp.URL
		if resp.StreamFailed {
			return nil, &streamStartFailure{c.providerError(resp)}
		}
		return nil, c.providerError(resp)
	}
	if c.sys != nil {
		return c.readSystemOne(ctx, resp)
	}
	return resp, nil
}

// routed sends the headers that say how the router served the call.
func (c *call) routed(w Sink, res router.Result) {
	h := w.Header()
	h.Set("x-litellm-model-id", res.Deployment.ID)
	h.Set("x-litellm-attempted-retries", strconv.Itoa(res.Retries))
	h.Set("x-litellm-attempted-fallbacks", strconv.Itoa(res.Fallbacks))
	if res.Retries > 0 {
		h.Set("x-litellm-max-retries", strconv.Itoa(res.MaxRetries))
	}
}

// answered is how the deployment answered the call, its response read to the end (in the
// deployment's format, or the client's for a stream): the tokens its usage reports, whichever API's
// names it uses.
func (c *call) answered(resp map[string]any) router.Outcome {
	o := router.Outcome{Answered: true, FirstByte: c.completionStart}
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return o
	}
	count := func(keys ...string) int {
		for _, k := range keys {
			if n, ok := jsonvalue.Integer(usage[k]); ok {
				return int(n)
			}
		}
		return 0
	}
	o.OutputTokens = count("output_tokens", "completion_tokens")
	o.TotalTokens = count("total_tokens")
	if o.TotalTokens == 0 {
		// the Messages API's: its input tokens leave out the cache
		o.TotalTokens = count("input_tokens", "prompt_tokens") + count("cache_read_input_tokens") +
			count("cache_creation_input_tokens") + o.OutputTokens
	}
	return o
}

// routerCall is what the request asks of the router.
func (c *call) routerCall() (router.Call, error) {
	body := c.req.Body
	call := router.Call{Group: cmp.Or(c.routedGroup, c.req.Model), Pinned: c.pinned, Stream: c.req.Stream}
	if c.routedGroup != "" {
		call.Router = c.req.Model
	}
	if counter := c.s.tokens; counter != nil {
		call.InputTokens = func() int { return counter.Input(c.in.CallType, c.req.Body) }
	}
	call.NumRetries, call.RetryCountError = requestRetries(body["num_retries"])
	if v, ok := body["max_fallbacks"]; ok && v != nil {
		n, ok := wholeNumber(v)
		if !ok {
			return call, badRequest("max_fallbacks must be a whole number")
		}
		call.MaxFallbacks = &n
	}
	call.DisableFallbacks, _ = body["disable_fallbacks"].(bool)
	if name, ok := body["routing_strategy"].(string); ok {
		strategy, err := router.RequestStrategy(name)
		if err != nil {
			return call, badRequest(err.Error())
		}
		call.Strategy = strategy
	}
	lists := map[string]**router.FallbackList{
		"fallbacks":                &call.Fallbacks,
		"context_window_fallbacks": &call.ContextWindowFallbacks,
		"content_policy_fallbacks": &call.ContentPolicyFallbacks,
	}
	for name, dst := range lists {
		v, ok := body[name]
		if !ok {
			continue
		}
		// a list the request gives, null included, replaces the router's
		entries, isList := v.([]any)
		if v != nil && !isList {
			return call, badRequest(name + " must be a list")
		}
		l, err := router.ParseFallbacks(entries)
		if err != nil {
			return call, badRequest(name + ": " + err.Error())
		}
		*dst = &l
	}
	if v, ok := body["cooldown_time"]; ok && v != nil {
		n, isNumber := v.(json.Number)
		seconds, err := n.Float64()
		if !isNumber || err != nil || seconds < 0 {
			return call, badRequest("cooldown_time must be a number of seconds")
		}
		d := time.Duration(seconds * float64(time.Second))
		call.CooldownTime = &d
	}
	return call, nil
}

// requestRetries is a request's num_retries as LiteLLM's retry loop reads it, which never casts
// it: it compares it with 0 (`if num_retries > 0:`) and counts with `range(num_retries)`. A whole
// number counts (true and false are 1 and 0, a negative one none at all; JSON's numbers with a
// fraction or an exponent are floats: one that is 0 counts none, a negative one none at all). Any
// other value is no count: raised is the error the loop raises on reading it after a failure.
func requestRetries(v any) (n *int, raised string) {
	switch v := v.(type) {
	case nil:
		return nil, ""
	case bool:
		return new(map[bool]int{false: 0, true: 1}[v]), ""
	case json.Number:
		s := v.String()
		if !strings.ContainsAny(s, ".eE") {
			i, err := v.Int64()
			switch {
			case err == nil && i <= math.MaxUint32:
				return new(int(i)), ""
			case strings.HasPrefix(s, "-"):
				return new(-1), ""
			}
			// router-core counts at most a u32's worth
			return new(math.MaxUint32), ""
		}
		// one out of a float's range reads as an infinity
		f, err := v.Float64()
		switch {
		case err == nil && f == 0:
			return new(0), ""
		case f < 0 || err != nil && strings.HasPrefix(s, "-"):
			return new(-1), ""
		}
		return nil, "'float' object cannot be interpreted as an integer"
	case string:
		return nil, "'>' not supported between instances of 'str' and 'int'"
	case []any:
		return nil, "'>' not supported between instances of 'list' and 'int'"
	case map[string]any:
		return nil, "'>' not supported between instances of 'dict' and 'int'"
	}
	return nil, ""
}

// wholeNumber is a JSON number with no fraction.
func wholeNumber(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return int(i), err == nil
}

// parse reads the body and picks the deployment.
func (c *call) parse() error {
	dec := json.NewDecoder(bytes.NewReader(c.in.Body))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		c.unreadable = true
		he := &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyException",
			Detail: "invalid JSON body: the request body must be a JSON object"}
		if c.sys != nil {
			// the System One route reads the body itself (Invalid JSON payload)
			he.Param = "request_body"
		}
		return he
	}
	c.req.Body = body
	if !c.refused {
		// not of a request refused for its key, of which LiteLLM logs none
		c.builtInTools = callback.BuiltInTools(body)
		c.req.Auth.EndUserID = cmp.Or(c.req.Auth.EndUserID, hook.EndUser(c.in.Header, body))
	}
	if c.sys == nil {
		// what the proxy owns of the client's metadata, LiteLLM's proxy drops before it reads it
		hook.StripProxyOwnedMetadata(jsonvalue.Map(body["metadata"]), jsonvalue.Map(body["litellm_metadata"]))
	}
	if c.sys != nil && !c.refused {
		// a call refused for its key never reached the route's checks, which do not log
		if err := c.parseSystemOne(); err != nil {
			return err
		}
	}
	model, _ := body["model"].(string)
	if model == "" && c.sys == nil {
		// a System One call without one names no model group of the router's
		return badRequest("model is required")
	}
	c.req.Model = model
	c.req.Stream = body["stream"] == true && c.sys == nil
	c.req.Metadata = map[string]any{}
	if m, ok := body["litellm_metadata"].(map[string]any); ok {
		maps.Copy(c.req.Metadata, m)
	}
	if g, ok := body["guardrails"]; ok {
		c.req.Metadata["guardrails"] = g
	}

	dep, ok := c.deployments().Find(model)
	if ok && c.in.CallType == hook.CallTypeCompletion && body["messages"] == nil {
		// the proxy's route checks it before it sends the call (_find_missing_required_body_param)
		c.deployment = dep
		return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyMissingRequiredParamError",
			Param: "messages", Refused: hook.RefusedBeforeParams,
			Detail: llm.OpenAIChatPath + ": Missing required parameter: 'messages'."}
	}
	if !ok {
		c.unknownModel = true
		detail := any(fmt.Sprintf("Invalid model name passed in model=%s. Call `/v1/models` to view available models for your key.", cmp.Or(model, "None")))
		if endpoint := routeEndpoint(c.in.CallType); endpoint != "" {
			// the proxy's route refuses it (ProxyModelNotFoundError), naming its endpoint
			detail = map[string]any{"error": endpoint + ": " + detail.(string)}
		}
		return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "ProxyModelNotFoundError", Detail: detail}
	}
	if prev, ok := body["previous_response_id"].(string); ok && c.in.CallType == hook.CallTypeResponses {
		// the response id names the deployment that holds the conversation: the call stays on it
		// when it is in the model group asked for, as LiteLLM's router pins it
		if d, ok := llm.DecodeResponseID(prev); ok {
			if pinned, ok := c.deployments().FindByID(d.ModelID); ok {
				c.holder = &pinned
				if pinned.ModelName == model {
					dep = pinned
					c.pinned = pinned.ID
				}
			}
			body["previous_response_id"] = d.ResponseID
		}
	}
	// the deployment the router will pick from, until it does (a refused call is logged with it)
	c.deployment = dep
	return nil
}

// routeEndpoint is the endpoint LiteLLM's proxy names in its refusal of an unknown model
// (ROUTE_ENDPOINT_MAPPING); empty for the routes whose refusal names none.
func routeEndpoint(ct hook.CallType) string {
	switch ct {
	case hook.CallTypeCompletion:
		return llm.OpenAIChatPath
	case hook.CallTypeSystemOne:
		return "/systemone"
	}
	return ""
}

// use makes d the deployment of the call, with the translation its API needs.
func (c *call) use(d llm.Deployment) error { return c.useWith(d, nil) }

// useWith is use for a hop whose fallback overrides params.
func (c *call) useWith(d llm.Deployment, params map[string]any) error {
	if c.sys != nil {
		c.bridge = nil
		return c.useSystemOne(d, params)
	}
	model := c.req.Model
	if d.Provider == llm.ProviderTypeSafe {
		return badRequest(fmt.Sprintf("model=%s is a typesafe deployment of %s: it serves the System One API (/v1/systemone) alone, not %s",
			model, d.UpstreamModel, c.in.Route))
	}
	if !d.Serves(c.in.CallType) {
		return badRequest(fmt.Sprintf("model=%s is a %s deployment of %s: %s on it is not served by this proxy, "+
			"which sends Bedrock the Messages API (InvokeModel for Claude) and the models LiteLLM reaches through Converse",
			model, d.Provider, d.UpstreamModel, c.in.Route))
	}
	b, ok := bridgeFor(c.in.CallType, d.API(c.in.CallType))
	if !ok {
		return badRequest(fmt.Sprintf("model=%s is an %s deployment; %s cannot be served by it", model, d.Provider, c.in.Route))
	}
	if b != nil && b.bind != nil {
		b = b.bind(d)
	}
	c.bridge = b
	c.deployment = d
	c.endpoint, c.sent, c.mapped, c.chatUsage = "", nil, nil, nil
	c.answeredModel, c.billStamped, c.upstreamCost, c.loggedModel = "", false, nil, ""
	return nil
}

// preCall runs the pre_call guardrails, then the callbacks' pre-call hooks.
func (c *call) preCall(ctx context.Context) error {
	if c.sys != nil {
		before := systemOneSnapshot(c.req.Body)
		if err := c.runPreCall(ctx); err != nil {
			return err
		}
		return c.syncSystemOne(before)
	}
	return c.runPreCall(ctx)
}

func (c *call) runPreCall(ctx context.Context) error {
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
	// LiteLLM's own hooks run after those of the config
	return c.checkThread(ctx)
}

// dropsParams is whether the call is sent without the parameters the provider has no equivalent
// for, instead of being refused.
func (c *call) dropsParams() bool { return c.dropsParamsWith(nil) }

// dropsParamsWith is dropsParams for a fallback hop: its drop_params (params) wins over the body's,
// as LiteLLM reads drop_params from the call's parameters, which the hop overrides.
func (c *call) dropsParamsWith(params map[string]any) bool {
	var requested *bool
	v, ok := params["drop_params"]
	if !ok {
		v, ok = c.req.Body["drop_params"]
	}
	if ok {
		on, _ := llm.ParseFlag(v)
		requested = &on
	}
	return c.deployment.DropParams.For(requested, llm.IsCodingAgent(c.in.Header.Get("User-Agent")))
}

// withAllowed is body, a request of the client's, with the allowed_openai_params of the deployment when it says
// nothing of it.
func (c *call) withAllowed(body map[string]any) map[string]any {
	if _, ok := body["allowed_openai_params"]; ok || c.deployment.AllowedOpenAIParams == nil {
		return body
	}
	body = maps.Clone(body)
	body["allowed_openai_params"] = c.deployment.AllowedOpenAIParams
	return body
}

// upstreamBody is the request as the provider gets it; params override the client's (a fallback
// hop's).
func (c *call) upstreamBody(params map[string]any) ([]byte, error) {
	if c.sys != nil {
		return c.sys.call.UpstreamBody(), nil
	}
	body := maps.Clone(c.req.Body)
	if c.continued != nil {
		body = maps.Clone(c.continued)
		if c.in.CallType == hook.CallTypeResponses &&
			responsesbridge.TakesPrefill(cmp.Or(c.deployment.BaseModel, c.deployment.Model()), c.deployment.AssistantPrefill) {
			body = c.continuation.Prefilled(body)
		}
	}
	maps.Copy(body, params)
	body = c.withAllowed(body)
	for _, k := range proxyOnlyFields {
		delete(body, k)
	}
	for _, k := range []string{"metadata", "litellm_metadata"} {
		if m, ok := body[k].(map[string]any); ok {
			body[k] = router.WithoutStamps(m)
		}
	}
	extra, given := nativeparams.ExtraBody(body), body["extra_body"]
	allowed, streamOptions := chatparams.Allowed(body), body["stream_options"]
	native := c.bridge == nil && c.in.CallType == hook.CallTypeResponses
	if c.bridge == nil {
		// a provider of the call's own API gets the fields that API names alone
		switch c.in.CallType {
		case hook.CallTypeResponses:
			body = nativeparams.Responses(body, nativeparams.MetadataOrder(c.in.Body))
		case hook.CallTypeAnthropicMessages:
			body = nativeparams.Messages(body)
			if c.deployment.Provider == llm.ProviderAnthropic {
				dropped, err := responsesbridge.CheckMessagesParams(c.deployment.UpstreamModel, body, c.dropsParams())
				if err != nil {
					return nil, err
				}
				if len(dropped) > 0 {
					logged := maps.Clone(c.req.Body)
					for _, k := range dropped {
						delete(logged, k)
					}
					c.logsParams(logged)
				}
			}
		}
	}
	model := c.deployment.UpstreamModel
	if c.deployment.Provider == llm.ProviderAzure {
		model = llm.AzureDeploymentName(model)
	}
	body["model"] = model
	if c.bridge != nil {
		opts := levelsOf(c.deployment, translate.RequestOptions{DropParams: c.dropsParams(), Provider: string(c.deployment.Provider)})
		if c.deployment.API(c.in.CallType) == llm.ProviderBedrockConverse {
			opts.Betas = anthropicbeta.Supported(anthropicbeta.BedrockConverse, c.namedBetas())
			c.beta = anthropicbeta.Join(opts.Betas)
		}
		if c.deployment.API(c.in.CallType) == llm.ProviderOpenAI && !strings.HasPrefix(c.deployment.UpstreamModel, "responses/") {
			opts.Efforts = c.s.capabilities.Efforts(string(c.deployment.Provider), model,
				cmp.Or(c.deployment.ParamsBaseModel, c.deployment.BaseModel), c.deployment.Info)
		}
		translated, chat, err := c.bridge.request(body, model, opts)
		switch {
		case c.in.CallType == hook.CallTypeCompletion && err == nil:
			logged := maps.Clone(c.attempted().Body)
			for k := range logged {
				if v, ok := c.continued[k]; ok {
					logged[k] = v // a continuation lowers the output limits
				}
			}
			// the log reads the messages where a during_call guardrail masks them, and a system passed on too
			delete(logged, "messages")
			if c.deployment.Provider != llm.ProviderBedrock {
				delete(logged, "system")
			}
			if chat != nil {
				effortlevels.Log(logged, chat)
			}
			c.logsParams(chatparams.WithoutSensitiveKeys(logged))
		case chat == nil:
		default:
			// the bridges ask the chat call for a stream with its usage; the Responses API's says so too when
			// the client asks for none
			if c.req.Stream {
				chat["stream"], chat["stream_options"] = true, map[string]any{"include_usage": true}
			} else if c.in.CallType == hook.CallTypeResponses && c.req.Body["stream"] == false {
				chat["stream"] = false
			}
			c.logsParams(chatparams.Logged(string(c.deployment.Provider), chat))
		}
		if err != nil {
			return nil, err
		}
		body = translated
		c.translated = translated
		if c.bridge.betas != nil {
			// LiteLLM's chat translation: the betas the Anthropic API is known to take alone
			c.beta = anthropicbeta.Join(anthropicbeta.Supported(anthropicbeta.Anthropic, append(c.namedBetas(), c.bridge.betas(body)...)))
		}
		if c.req.Stream {
			body["stream"] = true
		}
	}
	if c.deployment.API(c.in.CallType) == llm.ProviderOpenAI {
		// a Responses API request, translated or not: with the parameters its model takes
		mapped, err := responsesparams.Map(body, c.deployment, responsesparams.Options{Capabilities: c.s.capabilities, DropParams: c.dropsParams(),
			Allowed: allowed, StreamOptions: streamOptions})
		if err != nil {
			return nil, err
		}
		body = mapped
		viaChat := !native && c.deployment.Provider == llm.ProviderAzure && strings.HasPrefix(c.deployment.UpstreamModel, "responses/")
		if viaChat {
			// LiteLLM reaches it through a chat call, which asks for no encrypted reasoning; a deployment with
			// messages_api: responses is sent what LiteLLM sends OpenAI
			delete(body, "include")
		}
		c.logsParams(body)
		if !viaChat {
			if err := nativeparams.CheckExtraBody(given, c.req.Stream || !native); err != nil {
				return nil, err
			}
		}
		if c.deployment.Provider == llm.ProviderAzure {
			body = azureresponses.Request(body, c.dropsParams())
		}
	}
	if native {
		maps.Copy(body, extra)
	}
	if c.bridge == nil && c.in.CallType == hook.CallTypeAnthropicMessages {
		if c.beta = anthropicbeta.Join(c.namedBetas()); c.deployment.Provider == llm.ProviderAnthropic {
			c.beta = anthropicbeta.Messages(body, c.namedBetas())
		}
	}
	return json.Marshal(body)
}

// namedBetas are the betas the client and the deployment's extra_headers name. The Messages API's
// native call unites them (_merge_messages_header_sources); litellm.completion, which every other
// call goes through, lays the client's header over the deployment's.
func (c *call) namedBetas() []string {
	client := c.in.Header.Values(anthropicbeta.Header)
	if c.bridge != nil && len(client) > 0 {
		return anthropicbeta.Split(append(client, c.threadBeta)...)
	}
	return anthropicbeta.Split(append(anthropicbeta.InHeaders(c.extraHeaders()), client...)...)
}

// upstreamHeader is the header the call is sent with, and the deployment it is sent to: the betas of
// its extra_headers are among the header's (beta) on a provider that takes betas.
func (c *call) upstreamHeader() (http.Header, llm.Deployment) {
	d := c.deployment
	d.ExtraHeaders = c.extraHeaders()
	header := forwardHeaders(d.API(c.in.CallType), c.in.Header)
	if d.Provider != llm.ProviderAnthropic && d.Provider != llm.ProviderBedrock {
		return header, d
	}
	header.Del(anthropicbeta.Header)
	if c.beta != "" {
		header.Set(anthropicbeta.Header, c.beta)
	}
	if len(anthropicbeta.InHeaders(d.ExtraHeaders)) > 0 {
		d.ExtraHeaders = maps.Clone(d.ExtraHeaders)
		maps.DeleteFunc(d.ExtraHeaders, func(k, _ string) bool { return http.CanonicalHeaderKey(k) == anthropicbeta.Header })
	}
	return header, d
}

// logsParams makes params, the request's parameters as LiteLLM maps them for the provider, what the call is
// logged with, beside the messages (or input) LiteLLM was called with: the client's, not the translated ones.
// The system prompt of a translated Messages call is in neither.
func (c *call) logsParams(params map[string]any) {
	c.mapped = maps.Clone(params)
	delete(c.mapped, "input")
	c.sent = &llm.Sent{Request: c.mapped}
}

type upstreamResult struct {
	resp *llm.UpstreamResponse
	err  error
}

// send calls the provider (see moderated).
func (c *call) send(ctx context.Context, body []byte) (*llm.UpstreamResponse, error) {
	header, deployment := c.upstreamHeader()
	if c.sys != nil {
		header = c.systemOneHeaders()
	}
	upstreamReq := llm.UpstreamRequest{
		Deployment: deployment,
		Method:     http.MethodPost,
		Path:       c.upstreamPath(),
		Header:     header,
		Body:       body,
		Stream:     c.req.Stream,
		DropParams: c.dropsParams(),
		Client:     c.in.Body,
	}
	return c.moderated(ctx, func(ctx context.Context) (*llm.UpstreamResponse, error) {
		return c.gatewaySend(ctx, upstreamReq)
	})
}

// moderated answers the call with answer while the during_call guardrails and moderation hooks
// run; a rejection cancels it.
func (c *call) moderated(ctx context.Context, answer func(context.Context) (*llm.UpstreamResponse, error)) (*llm.UpstreamResponse, error) {
	moderations := c.moderations()
	if len(moderations) == 0 {
		return answer(ctx)
	}
	// The call is canceled when a check rejects it; else when its response is closed, so a stream is
	// read to its end after the checks are done.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan upstreamResult, 1)
	go func() {
		resp, err := answer(ctx)
		done <- upstreamResult{resp, err}
	}()
	for _, m := range moderations {
		if err := m(ctx); err != nil {
			cancel()
			if r := <-done; r.resp != nil {
				_ = r.resp.Body.Close()
			}
			// a guardrail's verdict: no other deployment is asked
			return nil, router.Final(err)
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

// Failure is the failure of the provider's stream that the body reports when it is a relayed
// stream's (llm.RelayedBody), nil else.
func (b *cancelOnClose) Failure() error {
	if r, ok := b.ReadCloser.(llm.RelayedBody); ok {
		return r.Failure()
	}
	return nil
}

// moderations are the during_call checks.
func (c *call) moderations() []func(context.Context) error {
	// an auto router's classifier call runs none: the call it is made for runs them
	if c.internal || c.classifies != nil {
		return nil
	}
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
	req.Sent = &llm.Sent{Request: c.mapped}
	resp, err := c.s.gateway.Send(ctx, req)
	c.sent = req.Sent
	if err == nil {
		return resp, nil
	}
	// LiteLLM's log names the URL before the provider answers (pre_call)
	c.endpoint = req.Sent.URL
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		if hook.ProxyClass(he.Class) {
			// the proxy's own check, which LiteLLM makes before it routes: no deployment takes it
			return nil, router.Final(err)
		}
		// refused before it was sent: no failure of the deployment
		return nil, router.Unsent(err)
	}
	return nil, unreachable(ctx, c.deployment.ErrorProvider(c.in.CallType), err)
}

// unreachable is the error of a provider that did not answer; a request the gateway refused to send
// (a *hook.HTTPError), or failed to authenticate (a *hook.ServiceError: Azure's Microsoft Entra ID
// token), reaches the client as it is.
func unreachable(ctx context.Context, p llm.Provider, err error) error {
	if _, ok := errors.AsType[*hook.HTTPError](err); ok {
		return err
	}
	if _, ok := errors.AsType[*hook.ServiceError](err); ok {
		return err
	}
	switch {
	case contextCanceled(ctx) && !errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return &hook.ServiceError{Service: string(p), StatusCode: http.StatusRequestTimeout, Message: "Request timed out: " + err.Error()}
	default:
		return &hook.ServiceError{Service: string(p), StatusCode: http.StatusInternalServerError, Class: "APIConnectionError", Message: "Connection error: " + err.Error()}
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
	case hook.CallTypeSystemOne:
		return "/v1/systemone"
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
	provider := c.deployment.ErrorProvider(c.in.CallType)
	err := providerError(provider, resp)
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok {
		svc.Class = llm.ProviderErrorClass(provider, svc.StatusCode, string(svc.Body))
		// the router waits as the provider asks; the client's answer does not say it (LiteLLM's)
		svc.Header.Del("Retry-After")
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && c.bridge == nil && provider == llm.ProviderAzure {
		code := svc.ProviderCode()
		azureError(svc)
		if c.deployment.AzureModel {
			// the openai SDK's error, which LiteLLM logs with the provider's code
			svc.Code = cmp.Or(svc.Code, code)
		}
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && c.sys != nil {
		// LiteLLM maps the provider's error to its exception, which the client gets in the proxy's
		// envelope
		svc.Body, svc.Type = nil, exceptionType(svc.StatusCode)
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && c.bridge != nil {
		if c.bridge.upstreamError != nil {
			svc.StatusCode, svc.Class, svc.Message = c.bridge.upstreamError(svc.StatusCode, strings.TrimSpace(string(svc.Body)))
		}
		if c.in.CallType == hook.CallTypeCompletion && (c.deployment.Provider == llm.ProviderAzure || c.deployment.Provider == llm.ProviderOpenAI) {
			// the provider's own Chat Completions API: the openai SDK's error, which the proxy answers
			// with its param and code (as an Azure error), and logs with the provider's code
			code := svc.ProviderCode()
			azureError(svc)
			svc.Code = cmp.Or(svc.Code, code)
		} else {
			svc.Code, svc.Body = svc.ProviderCode(), nil
		}
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && resp.Class != "" {
		// a stream that failed before its first event: the exception LiteLLM raises is unmapped
		svc.Class = resp.Class
	}
	return err
}

// azureError makes an Azure OpenAI error response the OpenAI error LiteLLM's proxy answers it with,
// instead of passing it on as OpenAI's is: the status as its code, Azure's param, and Azure's code in
// provider_specific_fields; a content filter's also carries Azure's error and its inner error
// (AzureOpenAIExceptionMapping.create_content_policy_violation_error). The logs keep Azure's code
// only for a content filter, as LiteLLM's _keep_logged_error_code does.
func azureError(svc *hook.ServiceError) {
	var body struct {
		Error map[string]any `json:"error"`
	}
	_ = json.Unmarshal(svc.Body, &body)
	azure := body.Error
	code, _ := azure["code"].(string)
	svc.Param, _ = azure["param"].(string)
	svc.Code, svc.Body, svc.Fields = "", nil, nil
	if code != "" {
		svc.Fields = map[string]any{"code": code}
	}
	if svc.Class == "ContentPolicyViolationError" {
		inner, ok := azure["inner_error"]
		if !ok {
			inner = azure["innererror"]
		}
		var azureErr any
		if len(azure) > 0 {
			azureErr = azure
		}
		svc.Fields = map[string]any{"code": cmp.Or(code, "content_policy_violation"), "azure_error": azureErr, "inner_error": inner, "innererror": inner}
		svc.Code = code
	}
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
		return unreachable(ctx, c.deployment.ErrorProvider(c.in.CallType), err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		// not a JSON object: nothing to check or rewrite, and no answer the router learns from
		c.done(router.Outcome{})
		c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
		_, _ = w.Write(raw)
		c.logSuccess(ctx)
		return nil
	}
	changed := false
	upstreamModel, _ := body["model"].(string)
	if c.bridge != nil {
		if c.bridge.reportedTotal != nil {
			c.reportedTotal = c.bridge.reportedTotal(body)
		}
		if c.bridge.chatUsage != nil {
			c.chatUsage = c.bridge.chatUsage(body)
		}
		if c.bridge.answeredModel != nil {
			c.answeredModel = c.bridge.answeredModel(body)
		}
		// the translation names the model the client asked for when the proxy restamps it anyway,
		// else the one LiteLLM's translation names (see publicModel)
		if body, err = c.bridge.response(body, c.withAllowed(c.req.Body), c.publicModel(), c.deployment.UpstreamModel); err != nil {
			return err
		}
		changed = true
	}
	// the answer is in hand, in the client's format: the deployment is done with the call, as
	// LiteLLM's slot and least-busy count are, before the guardrails and hooks run
	c.done(c.answered(body))
	c.response, c.whole = body, true
	c.loggedModel = c.loggedResponseModel(upstreamModel)
	changed = c.encodeResponseID(body) || changed

	if c.cache.store {
		answer := raw
		if changed {
			answer, _ = json.Marshal(body)
		}
		c.storeAnswer(ctx, body, answer)
	}
	if c.classifies != nil {
		// an auto router's classifier call runs none of the checks
		_, _ = w.Write(raw)
		c.logSuccess(ctx)
		return nil
	}
	if raw, err = c.postCall(ctx, w, body, raw, changed); err != nil {
		return err
	}
	c.recordMessage(ctx, raw)
	c.costHeaders(w.Header())
	upstream := resp.Header
	if c.sys != nil {
		// LiteLLM answers with its own response, none of the provider's headers
		w.Header().Set("Content-Type", "application/json")
		upstream = nil
	}
	c.writeHeader(ctx, w, upstream, body, http.StatusOK)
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
	if c.whole {
		// the provider billed the answer the block replaces
		c.charge()
		c.whole = false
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
	if c.sys != nil && c.sys.silent {
		// refused by the System One route before it routes the call: no call id, and no log
		w.Header().Del("x-litellm-call-id")
		setHeaders(w.Header(), cost.FailedHeaders())
		c.hookHeaders(ctx, w, nil)
		return out
	}
	if !c.recovering {
		// a failure is not the tier's answer: LiteLLM tells none of the routing, a fallback's either,
		// only the classifier's cost; but it had the headers from a stream the provider opened
		for _, k := range routerHeaders {
			w.Header().Del(k)
		}
	}
	if c.unreadable {
		// a body that is no JSON object: LiteLLM's proxy refuses it before it gives the call an id,
		// though it logs the failure
		w.Header().Del("x-litellm-call-id")
	}
	switch {
	case isStreamFailure(err):
		// the failure of a stream, answered before its output: LiteLLM answers it with the stream's
		// logging object, which the stream's start gave a breakdown of zeros
		c.streamFailed = true
		c.streamCostHeaders(w.Header())
	case c.stored:
		// a call that generates nothing: LiteLLM breaks its cost of 0 down (_ZERO_COST_BREAKDOWN)
		setHeaders(w.Header(), cost.FailedHeaders())
		setHeaders(w.Header(), cost.StreamHeaders())
	case c.reachedHandler(err):
		setHeaders(w.Header(), cost.FailedHeaders())
	}
	c.hookHeaders(ctx, w, nil)
	c.log(ctx, err)
	return out
}

// isStreamFailure is whether err is the failure of a stream the provider opened, before its output;
// not of a Chat Completions stream's first event (see hop.unopened).
func isStreamFailure(err error) bool {
	if ce, ok := errors.AsType[*cutError](err); ok {
		return !ce.hop.unread
	}
	_, ok := errors.AsType[*streamStartFailure](err)
	return ok
}

// reachedHandler is whether LiteLLM's proxy fails the call in its request processing, whose
// exception handler answers with the cost headers: not a key that did not authenticate, a body that
// is not JSON, or a required parameter its route checks before (ProxyMissingRequiredParamError).
func (c *call) reachedHandler(err error) bool {
	if c.refused || c.unreadable {
		return false
	}
	he, ok := errors.AsType[*hook.HTTPError](err)
	// a Chat Completions call lacking its messages is refused in the request processing
	return !ok || he.Class != "ProxyMissingRequiredParamError" || c.in.CallType == hook.CallTypeCompletion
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

// log logs the call: its success, with the group of the fallback that served it and the parameters
// of the request that hop was sent; or its failure (see logFailure).
func (c *call) log(ctx context.Context, err error) {
	in := c.payloadInput(err)
	in.Response = c.response
	if _, named := c.response["model"]; named && c.loggedModel != "" {
		in.Response = maps.Clone(c.response)
		in.Response["model"] = c.loggedModel
	}
	in.ReportedTotal, in.ChatUsage = c.reportedTotal, c.chatUsage
	if err != nil {
		in.Counted = c.counted
	}
	p := c.payload(in)
	if c.servedGroup != "" {
		p.ModelGroup = c.servedGroup
	}
	c.priced(p, in.Counted, err)
	c.cacheHitLog(p)
	if err != nil {
		if !c.ended {
			c.logFailure(ctx, in, p, failedCall)
		}
		return
	}
	for k := range p.ModelParameters {
		if v, ok := c.continued[k]; ok && in.Sent == nil {
			// a continuation lowers the output limits
			p.ModelParameters[k] = callback.LoggedValue(v)
		}
	}
	c.emit(ctx, in, p)
}

// failure is what a logged failure is the failure of.
type failure int

const (
	// failedCall: the call, which no attempt may take over any more
	failedCall failure = iota
	// failedAttempt: an attempt, before its stream (refused, or answered with an error)
	failedAttempt
	// failedStream: a stream, cut or broken
	failedStream
)

// logFailure emits the log of a failure of what as LiteLLM does. The attempts of a Responses call
// share one logging object, which logs the call's first failure alone. Those of a Messages call
// share one for their failures before a stream (the first is logged), while each stream logs its
// own failure; the call's own failure is logged only if nothing was, or an attempt served it.
func (c *call) logFailure(ctx context.Context, in callback.PayloadInput, p *callback.StandardLoggingPayload, what failure) {
	if c.in.CallType != hook.CallTypeAnthropicMessages {
		if c.failureLogged {
			return
		}
	} else {
		switch what {
		case failedAttempt:
			if c.attemptLogged {
				return
			}
			c.attemptLogged = true
		case failedCall:
			if c.failureLogged && !c.served {
				return
			}
		}
	}
	c.failureLogged = true
	c.emit(ctx, in, p)
}

// payload is the logging payload of in: with the parameters of the call LiteLLM's optional_params
// hold (loggedParam), and without the stream flag on a failure, as LiteLLM logs it.
func (c *call) payload(in callback.PayloadInput) *callback.StandardLoggingPayload {
	p := callback.NewPayload(in)
	p.BuiltInToolsParams = c.builtInTools.Logged()
	if c.deployment.AzureModel && in.Provider != "" {
		p.Model = c.deployment.Model()
		if svc, ok := errors.AsType[*hook.ServiceError](in.Err); ok && p.ErrorInformation.LLMProvider != nil && *p.ErrorInformation.LLMProvider == in.Provider {
			p.ErrorInformation.LLMProvider = new(svc.Service)
		}
		if in.Err != nil || c.req.Stream || c.in.CallType != hook.CallTypeAnthropicMessages {
			// the answer of a Messages call names the model with the provider it was called through
			p.HiddenParams.LiteLLMModelName = callback.OptionalString(p.Model)
		}
	}
	if _, ok := p.ModelParameters["reasoning_effort"]; ok && c.bridge == nil && c.in.CallType == hook.CallTypeResponses {
		p.ModelParameters["reasoning"] = nativeparams.Reasoning(p.ModelParameters)
	}
	if loggedParam := c.loggedParam(); loggedParam != nil {
		maps.DeleteFunc(p.ModelParameters, func(k string, _ any) bool { return !loggedParam(k) })
	}
	if _, ok := errors.AsType[*router.NoDeploymentsError](in.Err); ok {
		// no deployment was picked, so LiteLLM's proxy knows of no parameters
		p.ModelParameters = map[string]any{}
	}
	if c.stored && hook.RefusalOf(in.Err) == hook.RefusedByHook {
		p.Messages = []any{}
	}
	if in.Err != nil {
		p.Stream = false
	} else if c.served && c.reachedResponses() {
		// LiteLLM's iterator of a Responses stream logs it with the cache_hit it was made with, none
		// (ResponsesAPIStreamingIterator); its other streams say they were no hit
		p.CacheHit = nil
	}
	return p
}

// reachedResponses is whether the call is served by its deployment's Responses API, translated or not.
func (c *call) reachedResponses() bool {
	return c.sys == nil && c.upstreamPath() == upstreamPath(hook.CallTypeResponses)
}

// loggedParam is whether a request field is among the optional_params LiteLLM logs of the call on
// its deployment, or nil when they hold every field it logs: a provider of the call's own API gets
// the fields that API names alone, and an OpenAI or Azure chat call takes the OpenAI parameters,
// the others going in its extra_body.
func (c *call) loggedParam() func(string) bool {
	if c.deployment.Provider == "" || c.sys != nil {
		return nil
	}
	switch {
	case c.bridge == nil && c.in.CallType == hook.CallTypeResponses:
		return nativeparams.IsResponsesParam
	case c.bridge == nil && c.in.CallType == hook.CallTypeAnthropicMessages:
		return nativeparams.IsMessagesParam
	case c.in.CallType == hook.CallTypeCompletion:
		switch c.deployment.API(c.in.CallType) {
		case llm.ProviderOpenAIChat, llm.ProviderAzureChat:
			return chatparams.IsOpenAIParam
		}
	}
	return nil
}

// logAttempt logs an attempt that failed with err, on its deployment.
func (c *call) logAttempt(ctx context.Context, err error) {
	if ce, ok := errors.AsType[*cutError](err); ok {
		ce.hop.reported = true
		in, p := c.streamFailure(ce.hop, ce.err)
		c.logFailure(ctx, in, p, failedStream)
		return
	}
	in := c.payloadInput(err)
	// the call goes on: the row keeps the request as it is now
	in.Request = c.snapshot()
	p := c.payload(in)
	p.ModelGroup = c.group
	if isStreamFailure(err) {
		c.streamFailed = true
	}
	if c.streamFailed {
		p.CostBreakdown = cost.UnpricedBreakdown()
	}
	c.logFailure(ctx, in, p, failedAttempt)
}

// logStream logs the call once h, its last stream, ended with the failure err: a stream whose
// connection dropped, or a Responses stream cut for its failure, is logged as LiteLLM's router logs a
// stream's failure (see streamFailure); any other failure as the call's. A Messages stream that
// relayed the provider's error event is a failure too, which LiteLLM logs as a success.
func (c *call) logStream(ctx context.Context, h *hop, err error) {
	if h.reported {
		// the attempt logged the stream's failure as it failed
		return
	}
	if _, dropped := h.dropped(); dropped || c.in.CallType == hook.CallTypeResponses && h.cut != nil {
		in, p := c.streamFailure(h, err)
		c.logFailure(ctx, in, p, failedStream)
		return
	}
	if err != nil && (h.chat != nil || h.exception() != nil) {
		// LiteLLM logs the usage of a Bedrock stream that failed as it counted it so far
		c.counted = h.counted()
	}
	c.streamFailed = c.streamFailed || err != nil
	c.log(ctx, err)
}

// streamFailure is the log of h's stream, which failed with err: on h's deployment, with the failure
// LiteLLM logs (see hop.logged) and the usage of the stream so far (see hop.counted).
func (c *call) streamFailure(h *hop, err error) (callback.PayloadInput, *callback.StandardLoggingPayload) {
	c.on(h)
	in := c.payloadInput(h.logged(err))
	// logged by the router, not by the stream; the call may go on, so the row keeps the request
	// as it is now
	req := c.snapshot()
	req.Stream = false
	in.Request = req
	in.Counted = h.counted()
	p := c.payload(in)
	p.ModelGroup = h.result.Group
	c.streamFailed = true
	p.CostBreakdown = c.countedBreakdown(in.Counted)
	return in, p
}

// attempted is the request as the last attempt sent it, for its log: with the model parameters a
// fallback sets over it. What else a fallback may set (its api_key, its headers, any other
// credential) is never logged, nor is a parameter LiteLLM does not know
// (get_standard_logging_model_parameters); tools and MCP servers are left out too, as their entries
// may carry credentials.
func (c *call) attempted() *hook.Request {
	if len(c.hopParams) == 0 || c.sys != nil {
		return c.req
	}
	req := *c.req
	req.Body = maps.Clone(c.req.Body)
	for k, v := range c.hopParams {
		if responsecache.ModelParam(k) && k != "tools" && k != "mcp_servers" {
			req.Body[k] = v
		}
	}
	return &req
}

// on makes h's stream what the call is logged with: its deployment, and what was sent to it.
func (c *call) on(h *hop) {
	c.deployment, c.endpoint, c.sent = h.deployment, h.resp.URL, h.sent
}

// snapshot is a copy of the request that later attempts do not change (a during_call guardrail
// rewrites the body), for a log emitted while the call goes on: callbacks read it concurrently.
func (c *call) snapshot() *hook.Request {
	req := *c.attempted()
	req.Body = deepCopy(req.Body)
	req.Metadata = deepCopy(c.req.Metadata)
	req.GuardrailInformation = slices.Clone(c.req.GuardrailInformation)
	return &req
}

func (c *call) payloadInput(err error) callback.PayloadInput {
	if _, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
		// no deployment was picked: the log names the group alone, and LiteLLM adds the system prompt of a
		// Messages call to the messages it logs for the deployment only
		req := *c.req
		if c.in.CallType == hook.CallTypeAnthropicMessages {
			req.Body = maps.Clone(req.Body)
			delete(req.Body, "system")
		}
		return callback.PayloadInput{
			Request: &req, Err: err, StartTime: c.req.StartTime, EndTime: time.Now(),
			ModelID: c.deployment.ID, RequesterIP: c.in.RequesterIP,
		}
	}
	return callback.PayloadInput{
		Request:             c.attempted(),
		Sent:                c.sentRequest(),
		Translated:          c.bridge != nil && c.in.CallType != hook.CallTypeCompletion,
		Err:                 err,
		StartTime:           c.req.StartTime,
		EndTime:             time.Now(),
		CompletionStartTime: c.completionStart,
		Provider:            string(c.deployment.Provider),
		APIBase:             c.apiBase(),
		UpstreamModel:       c.deployment.UpstreamModel,
		ModelID:             c.deployment.ID,
		RequesterIP:         c.in.RequesterIP,
		NoModel:             c.unknownModel,
		Unreadable:          c.unreadable,
	}
}

func (c *call) emit(ctx context.Context, in callback.PayloadInput, p *callback.StandardLoggingPayload) {
	if c.internal {
		return
	}
	if c.sys != nil {
		c.systemOneLog(p, in.Err)
	}
	if c.classifies != nil {
		c.classifierLog(p)
	}
	ev := &callback.LogEvent{Request: in.Request, Response: in.Response, Err: in.Err, StartTime: in.StartTime, EndTime: in.EndTime, Payload: p}
	if in.Err != nil {
		c.s.callbacks.LogFailure(ctx, ev)
		return
	}
	c.s.callbacks.LogSuccess(ctx, ev)
}

// sentRequest is the request to log in place of the client's, when the gateway or a bridge translated it
// or its parameters were mapped: LiteLLM logs the messages and system prompt it sent a provider of the
// call's own API, and the parameters it did not drop.
func (c *call) sentRequest() map[string]any {
	if c.sent == nil {
		return nil
	}
	return c.sent.Request
}

// apiBase is where the call was sent, for the log: none when it was refused.
func (c *call) apiBase() string {
	if c.refused {
		return ""
	}
	if c.bridge != nil && c.bridge.logsAPIBase {
		return c.deployment.APIBase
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
