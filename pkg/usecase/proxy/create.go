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
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azureresponses"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// proxyOnlyFields are the request fields for the proxy, never sent upstream.
var proxyOnlyFields = append([]string{"guardrails", "litellm_metadata", "drop_params", "cache", "user_config",
	"router_settings_override"}, routerFields...)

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
	// pinned is the deployment the call must stay on (the one holding its previous response).
	pinned string
	// addressed is the stored response the call addresses, and encodedID the id the router made for the
	// response it is answered with, which the id c.response has is encrypted from (see advertise)
	addressed responseid.Addressed
	encodedID string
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
	// fallbackStarted is set once a fallback's stream starts the client's, which it can before the
	// router returns it (while a retry or a further fallback could still take over) and so before
	// servedGroup is set
	fallbackStarted bool
	// translated is the request last sent to a provider of the other API.
	translated map[string]any
	// ownPriced are the pricedFields that the last request sent has not from the client's body, but from
	// its extra_body or what a fallback overrides
	ownPriced map[string]any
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
	// answeredModel is the model the upstream's translated response named, if the bridge tells it
	answeredModel string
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
	// routedGroup is the model group an auto router routed the call to ("" for none); rawModelName
	// answers with the routed model's own name, not the router's
	routedGroup string
	// items is what the client gets of the provider's objects, until it is recorded, unproven the objects the
	// request names that may be others' (see notes); itemsRefusal is why the call may not send the items of its input, to a
	// deployment that stores any
	items responseid.Output
	notes
	// ownNotes are the notes of the request itself, once an attempt added its own to them
	ownNotes *notes
	// tierFields are the fields of the request an auto router's tier set (see pinTierParams)
	tierFields map[string]any
	// standIns are the ids the proxy wrote in place of the containers of earlier calls that are not the caller's
	standIns     map[string]bool
	itemsRefusal error
	rawModelName bool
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
	err := c.parse()
	if c.unreadable {
		return err
	}
	if err := c.authorizeGrants(w); err != nil {
		return err
	}
	if err != nil {
		// LiteLLM's hooks run before it looks the model up and what the call misses
		return cmp.Or(c.authorize(ctx), err)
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
			if hook.RefusalOf(err) == hook.RefusedByHook {
				w.Header().Del("x-litellm-model-id")
			}
			return c.blockOr(ctx, w, err)
		}
		if c.pinned != "" {
			w.Header().Set("x-litellm-model-id", c.deployment.ID)
		}
		if err := c.autoRoute(ctx, w); err != nil {
			return err
		}
		if served, err := c.lookUp(ctx, w); served {
			return err
		}
	}
	// a stream that was cut never ended (see giveEvent)
	defer c.recordItems(ctx)
	call, err := c.routerCall(ctx)
	if err != nil {
		return err
	}
	cs := c.newClientStream(w)
	c.stream = cs
	res, err := c.router().Run(ctx, call, c.attemptStream)
	if err != nil {
		if ce, ok := errors.AsType[*cutError](err); ok {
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
		if nd, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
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
	if c.itemsRefusal != nil && d.StoresResponses() {
		return nil, router.Final(c.itemsRefusal)
	}
	c.startNotes(ctx)
	c.betas = nil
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
	body, err := c.upstreamBody(ctx, params)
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
func (c *call) routerCall(ctx context.Context) (router.Call, error) {
	body := c.req.Body
	// LiteLLM retries none of the attempts on the group an auto router routed to, only its fallbacks
	call := router.Call{Group: cmp.Or(c.routedGroup, c.req.Model), Pinned: c.pinned, Stream: c.req.Stream, Unretried: c.routedGroup != ""}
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
		if _, operators := c.tierFields[name]; !operators {
			if err := l.EachTarget(func(t *router.Target) error { return c.authorizeHop(ctx, t) }); err != nil {
				return call, err
			}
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
	c.answeredModel, c.billStamped, c.upstreamCost = "", false, nil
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
	return c.authorize(ctx)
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

// upstreamBody is the request as the provider gets it; params override the client's (a fallback
// hop's).
func (c *call) upstreamBody(ctx context.Context, params map[string]any) ([]byte, error) {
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
	for _, k := range proxyOnlyFields {
		delete(body, k)
	}
	operators, clients := c.fieldsOf(ctx, body, params)
	if c.bridge == nil && c.in.CallType == hook.CallTypeResponses {
		// no parameter of LiteLLM's
		delete(body, "conversation")
	}
	// whether the answer is streamed is the client's to say (parse), and what the checks of the answer and
	// its bill go by: not a fallback's or a tier's
	if c.req.Stream {
		body["stream"] = true
	} else if v := body["stream"]; v != nil && v != false {
		delete(body, "stream")
	}
	// what says where the call goes, and with which credentials, is the deployment's (see useWith)
	llm.WithoutCallParams(body)
	extra := c.extraBody(body)
	if _, own := clients["extra_body"]; own && c.in.CallType != hook.CallTypeResponses {
		// a Responses call's was checked with the call (authorize, authorizeHop)
		checked, err := c.authorizeExtra(extra)
		if err != nil {
			return nil, router.Final(err)
		}
		extra = checked
	}
	c.ownPriced = map[string]any{}
	for _, k := range pricedFields {
		for _, own := range []map[string]any{params, extra} {
			if v, ok := own[k]; ok {
				c.ownPriced[k] = v
			}
		}
	}
	if c.bridge == nil {
		// a provider of the call's own API gets the fields that API names alone
		switch c.in.CallType {
		case hook.CallTypeResponses:
			body = nativeparams.Responses(body, nativeparams.MetadataOrder(c.in.Body))
		case hook.CallTypeAnthropicMessages:
			body = nativeparams.Messages(body)
		}
	}
	model := c.deployment.UpstreamModel
	if c.deployment.Provider == llm.ProviderAzure {
		model = llm.AzureDeploymentName(model)
	}
	body["model"] = model
	if c.bridge != nil {
		translated, err := c.bridge.request(body, model, translate.RequestOptions{DropParams: c.dropsParams()})
		if err != nil {
			return nil, err
		}
		body = translated
		c.translated = translated
		if c.bridge.betas != nil {
			c.betas = c.bridge.betas(body)
		}
		if c.req.Stream {
			body["stream"] = true
		}
	}
	rewritten := c.bridge != nil
	if c.deployment.Provider == llm.ProviderAzure && c.deployment.API(c.in.CallType) == llm.ProviderOpenAI {
		// what Azure's Responses API refuses, as LiteLLM leaves it out
		azure, err := azureresponses.Request(body, model, c.dropsParams())
		if err != nil {
			return nil, err
		}
		body, rewritten = azure, true
	}
	maps.Copy(body, extra)
	if c.upstreamPath() == upstreamPath(hook.CallTypeResponses) {
		c.comparesUpstream(body)
	}
	// what was made of the client's body can name what the body did not say it does: an item by the id of its own, a
	// file by a URL, or what a tool keeps in a field that is raised. Converse has no containers, files and vector
	// stores, and the arguments of a call are any names there.
	if c.upstreamPath() == llm.BedrockConversePath {
		return json.Marshal(body)
	}
	given := textsOf(operators)
	if rewritten {
		if err := c.s.vectorStores.Authorize(body, c.req.Auth, c.dropsParamsWith(params), false, given); err != nil {
			return nil, router.Final(err)
		}
		responses := c.upstreamPath() == upstreamPath(hook.CallTypeResponses)
		if items, err := c.authorizeNamed(ctx, body, responses, given); cmp.Or(err, items) != nil {
			return nil, router.Final(cmp.Or(err, items))
		}
	}
	c.noteOperators(operators, clients, body, given)
	return json.Marshal(body)
}

// pricedFields are the fields of a request that its price depends on (cost.Record).
var pricedFields = []string{"service_tier", "tools", "web_search_options"}

// extraBody takes the client's extra_body out of body, and returns the fields of it the provider gets:
// the OpenAI SDK, which LiteLLM calls OpenAI and Azure through, merges them into the request it sends. A
// Chat Completions call's own fields that are no OpenAI parameter are laid over them there. The guardrails
// read its content as they do the body's (apiformat.GuardRequest). Left out on purpose, where LiteLLM
// sends all but a Chat Completions call's model, are what the proxy decides or checks on the body alone:
// the credentials (llm.IsCredentialField), the model, whether the answer is streamed
// and with its usage, what is meant for the proxy (proxyOnlyFields), and an extra_body within it, which no
// guardrail reads.
func (c *call) extraBody(body map[string]any) map[string]any {
	extra := maps.Clone(nativeparams.ExtraBody(body))
	delete(body, "extra_body")
	maps.DeleteFunc(extra, func(k string, _ any) bool {
		return llm.IsCredentialField(k) || slices.Contains(proxyOnlyFields, k) ||
			slices.Contains([]string{"model", "stream", "stream_options", "extra_body"}, k)
	})
	switch c.deployment.API(c.in.CallType) {
	case llm.ProviderOpenAI:
		return extra
	case llm.ProviderOpenAIChat, llm.ProviderAzureChat:
		for k := range chatparams.ProviderSpecific(body) {
			delete(extra, k)
		}
		return extra
	}
	return nil
}

type upstreamResult struct {
	resp *llm.UpstreamResponse
	err  error
}

// send calls the provider (see moderated).
func (c *call) send(ctx context.Context, body []byte) (*llm.UpstreamResponse, error) {
	header := withBetas(forwardHeaders(c.deployment.API(c.in.CallType), c.in.Header), c.betas)
	if c.sys != nil {
		header = c.systemOneHeaders()
	}
	upstreamReq := llm.UpstreamRequest{
		Deployment: c.deployment,
		Method:     http.MethodPost,
		Path:       c.upstreamPath(),
		Header:     header,
		Body:       body,
		Stream:     c.req.Stream,
		DropParams: c.dropsParams(),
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
	resp, err := c.s.gateway.Send(ctx, req)
	if err == nil {
		return resp, nil
	}
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		if hook.ProxyClass(he.Class) {
			// the proxy's own check, which LiteLLM makes before it routes: no deployment takes it
			return nil, router.Final(err)
		}
		// refused before it was sent: no failure of the deployment
		return nil, router.Unsent(err)
	}
	err = unreachable(ctx, c.deployment.Provider, err)
	if e, ok := errors.AsType[*hook.ServiceError](err); ok {
		// Go's HTTP client names the URL it called, which may hold credentials
		e.Message = c.deployment.Redact(e.Message)
	}
	return nil, err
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

// providerError is the deployment's error response, passed to the client as it is, but for the
// credentials the deployment was called with: a provider that quotes the key it refuses would tell the
// client the proxy's.
func providerError(d llm.Deployment, resp *llm.UpstreamResponse) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	body = []byte(d.Redact(string(body)))
	return &hook.ServiceError{
		Service:    string(d.Provider),
		StatusCode: resp.StatusCode,
		Message:    errorMessage(body),
		Body:       body,
		Header:     clientHeaders(resp.Header),
	}
}

// providerError is the deployment's error response. Through a bridge its body is in the other API's
// format, so only its status and message reach the client, in the client's format.
func (c *call) providerError(resp *llm.UpstreamResponse) error {
	err := providerError(c.deployment, resp)
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok {
		svc.Class = llm.ProviderErrorClass(c.deployment.Provider, svc.StatusCode, string(svc.Body))
		// the router waits as the provider asks; the client's answer does not say it (LiteLLM's)
		svc.Header.Del("Retry-After")
	}
	if svc, ok := errors.AsType[*hook.ServiceError](err); ok && c.bridge == nil && c.deployment.Provider == llm.ProviderAzure {
		azureError(svc)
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
		return unreachable(ctx, c.deployment.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		// not a JSON object: nothing to check or rewrite, and no answer the router learns from
		c.done(router.Outcome{})
		if c.classifies == nil && len(c.s.guardrailsFor(c.req, guardrail.PostCall)) > 0 {
			// the client gets no answer its guardrails did not read
			return &hook.ServiceError{Service: string(c.deployment.Provider), StatusCode: http.StatusInternalServerError,
				Message: "the answer is no JSON object, which the guardrails of the call cannot check"}
		}
		c.writeHeader(ctx, w, resp.Header, nil, http.StatusOK)
		_, _ = w.Write(raw)
		c.logSuccess(ctx)
		return nil
	}
	changed := false
	if c.bridge != nil {
		if c.bridge.reportedTotal != nil {
			c.reportedTotal = c.bridge.reportedTotal(body)
		}
		if c.bridge.answeredModel != nil {
			c.answeredModel = c.bridge.answeredModel(body)
		}
		if body, err = c.bridge.response(body, c.req.Body, c.bridgeModel(body), c.deployment.UpstreamModel); err != nil {
			return err
		}
		changed = true
	}
	// the model the response named before it was given the client's, which the cache keeps
	var answered any
	if model, named := body["model"]; named && model != c.req.Model && c.answersAsAsked() {
		if c.bridge == nil {
			// the client gets the model it asked for; the call is priced by the one that answered
			c.answeredModel, _ = model.(string)
		}
		answered = model
		body["model"] = c.req.Model
		changed = true
	}
	// the answer is in hand, in the client's format: the deployment is done with the call, as
	// LiteLLM's slot and least-busy count are, before the guardrails and hooks run
	c.done(c.answered(body))
	c.response, c.whole = body, true
	changed = c.encodeResponseID(body) || changed
	c.giveItems(ctx, body)

	if c.cache.store {
		answer := raw
		if changed {
			// kept as LiteLLM's cache keeps it: naming the model that answered, which a hit is
			// priced by and gives the client's in its place as the call does
			kept := body
			if answered != nil {
				kept = maps.Clone(body)
				kept["model"] = answered
			}
			answer, _ = json.Marshal(kept)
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
	if c.routedGroup != "" && (c.servedGroup != "" || c.fallbackStarted) {
		// a fallback's answer is not the tier's: LiteLLM tells none of the routing
		for _, k := range routerHeaders {
			w.Header().Del(k)
		}
	}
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
	if c.routedGroup != "" {
		// a failure is not the tier's answer: LiteLLM tells none of the routing, only the
		// classifier's cost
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
		setHeaders(w.Header(), cost.StreamHeaders())
	case c.reachedHandler(err):
		setHeaders(w.Header(), cost.FailedHeaders())
	}
	c.hookHeaders(ctx, w, nil)
	c.log(ctx, err)
	return out
}

// isStreamFailure is whether err is the failure of a stream the provider opened, before its output.
func isStreamFailure(err error) bool {
	if _, ok := errors.AsType[*cutError](err); ok {
		return true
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

// outputLimits are the parameters a continuation is sent lower than the client's (midstream).
var outputLimits = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

func (c *call) logSuccess(ctx context.Context) {
	c.log(ctx, nil)
}

// log logs the call: its success, with the group of the fallback that served it and the parameters
// of the request that hop was sent; or its failure (see logFailure).
func (c *call) log(ctx context.Context, err error) {
	in := c.payloadInput(err)
	in.Response = c.response
	in.ReportedTotal = c.reportedTotal
	if err != nil {
		in.Counted = c.counted
	}
	p := c.payload(in)
	if c.servedGroup != "" {
		p.ModelGroup = c.servedGroup
		// the fallback's call is not the one the auto router routed, as LiteLLM logs it
		p.Metadata.RoutingDecision = nil
	}
	c.priced(p, in.Counted, err)
	c.cacheHitLog(p)
	if err != nil {
		if !c.ended {
			c.logFailure(ctx, in, p, failedCall)
		}
		return
	}
	for _, k := range outputLimits {
		// a continuation lowers them; the rest is the client's, which is logged without its credentials
		if v, ok := c.continued[k]; ok && p.ModelParameters[k] != nil {
			p.ModelParameters[k] = v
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
	if in.Err != nil {
		// a provider's error may quote the credentials it was sent, one of a stream too
		if p.ErrorStr != nil {
			p.ErrorStr = new(c.deployment.Redact(*p.ErrorStr))
		}
		p.ErrorInformation.ErrorMessage = c.deployment.Redact(p.ErrorInformation.ErrorMessage)
	}
	if loggedParam := c.loggedParam(); loggedParam != nil {
		maps.DeleteFunc(p.ModelParameters, func(k string, _ any) bool { return !loggedParam(k) })
	}
	if in.Err != nil {
		p.Stream = false
	}
	if c.refused {
		// LiteLLM logs it before it reads what else the body says
		p.Metadata.RequesterMetadata, p.BuiltInToolsParams.FileSearch = nil, nil
	}
	return p
}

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
	p.ModelGroup = c.groupOf(c.deployment.ModelName)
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
	c.deployment, c.endpoint = h.deployment, h.resp.URL
	in := c.payloadInput(h.logged(err))
	// logged by the router, not by the stream; the call may go on, so the row keeps the request
	// as it is now
	req := c.snapshot()
	req.Stream = false
	in.Request = req
	in.Counted = h.counted()
	p := c.payload(in)
	p.ModelGroup = c.groupOf(h.deployment.ModelName)
	c.streamFailed = true
	p.CostBreakdown = c.countedBreakdown(in.Counted)
	return in, p
}

// snapshot is a copy of the request that later attempts do not change (a during_call guardrail
// rewrites the body), for a log emitted while the call goes on: callbacks read it concurrently.
func (c *call) snapshot() *hook.Request {
	req := *c.req
	req.Body = deepCopy(c.req.Body)
	req.Metadata = deepCopy(c.req.Metadata)
	req.GuardrailInformation = slices.Clone(c.req.GuardrailInformation)
	return &req
}

func (c *call) payloadInput(err error) callback.PayloadInput {
	if _, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
		// no deployment was picked: the log names the group alone
		return callback.PayloadInput{
			Request: c.req, Err: err, StartTime: c.req.StartTime, EndTime: time.Now(),
			ModelID: c.deployment.ID, RequesterIP: c.in.RequesterIP,
		}
	}
	return callback.PayloadInput{
		Request:             c.req,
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
		c.systemOneLog(p)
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
