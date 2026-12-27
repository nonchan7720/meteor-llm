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
	"regexp"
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
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azureresponses"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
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
	// last is the deployment tried last, nil when none was; failures are the attempts that failed
	last     *llm.Deployment
	failures []attemptFailure
	// providerTime is how long the call waited for providers
	providerTime time.Duration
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
	// failedStream is what a stream that failed before its output says of itself, when its failure
	// answers the call
	failedStream *answer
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
	routedGroup  string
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
	if err := c.parse(); err != nil {
		return err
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
	call, err := c.routerCall()
	if err != nil {
		return err
	}
	cs := c.newClientStream(w)
	c.stream = cs
	res, err := c.router().Run(ctx, call, c.attemptStream)
	if err != nil {
		if _, ok := errors.AsType[*router.NoDeploymentsError](err); ok {
			c.last = nil
		}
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
		if f, ok := errors.AsType[*streamStartFailure](err); ok {
			cs.attempted(cs.fallbacks)
			c.failedStream = &f.answer
		}
		// LiteLLM's Messages API does not tell it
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
	return c.complete(ctx, w, resp, res)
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
				c.failures = append(c.failures, attemptFailure{err, d.ReadTimeout(c.req.Stream)})
				c.logAttempt(ctx, err)
			}
		}()
	}
	at, _ := router.AttemptingOf(ctx)
	c.stream.try(at)
	if c.in.CallType == hook.CallTypeCompletion {
		d.Timeout = cmp.Or(d.ChatTimeout, d.Timeout)
	}
	previous := c.last
	c.last = &d
	defer func() {
		if err != nil && c.sys != nil && c.sys.unprepared {
			// LiteLLM did not get to name the deployment
			c.last = previous
		}
	}()
	c.endpoint = ""
	resp, err := c.attempt(ctx, d, params)
	if err != nil {
		if f, ok := errors.AsType[*streamStartFailure](err); ok && c.in.CallType != hook.CallTypeCompletion {
			at.Result.Opened()
			f.answer.left = at.Result.Remaining(ctx, c.groupOf(at.Result.Group))
		}
		return err
	}
	c.endpoint = resp.URL
	if !c.streamed(resp) {
		if c.continuation != nil {
			// a response that is not a stream cannot continue one
			_ = resp.Body.Close()
			return &notStreamed{d.Provider}
		}
		if err := c.readAnswer(ctx, resp); err != nil {
			return err
		}
		c.plain = resp
		return nil
	}
	if c.in.CallType != hook.CallTypeCompletion {
		// only a chat stream holds its deployment's slot until it ends (see hop.watch)
		at.Result.FreeSlot()
	}
	h := c.stream.open(ctx, resp, at)
	if c.in.CallType != hook.CallTypeCompletion {
		// LiteLLM's attempt returns a chat stream once it read its first chunk (see hop.pass), any
		// other at once
		h.opened()
	}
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
			at, _ := router.AttemptingOf(ctx)
			return nil, &streamStartFailure{c.providerError(resp), answerOf(d, at.Result.Group, resp)}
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
	o := router.Outcome{Answered: true, FirstByte: c.completionStart, Counted: c.countedTokens(resp)}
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

// countedTokens are the tokens LiteLLM's router counts for the answer resp on its router-wide usage:
// the total the answer reports (total_tokens, router_rust/core.py), which it finds none of in a
// Messages answer; a Messages stream's by its frames, a chat stream's as it adds them up.
func (c *call) countedTokens(resp map[string]any) int {
	usage, _ := resp["usage"].(map[string]any)
	sum := func(keys ...string) int {
		var total int64
		for _, k := range keys {
			if n, ok := jsonvalue.Integer(usage[k]); ok {
				total += n
			}
		}
		return int(max(total, 0))
	}
	switch {
	case c.in.CallType == hook.CallTypeAnthropicMessages && !c.req.Stream:
		return 0
	case c.in.CallType == hook.CallTypeAnthropicMessages:
		return sum("input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens")
	case c.in.CallType == hook.CallTypeCompletion && c.req.Stream:
		return sum("prompt_tokens", "completion_tokens")
	}
	return sum("total_tokens")
}

// routerCall is what the request asks of the router.
func (c *call) routerCall() (router.Call, error) {
	body := c.req.Body
	// LiteLLM retries none of the attempts on the group an auto router routed to, only its fallbacks
	call := router.Call{
		Group: cmp.Or(c.routedGroup, c.req.Model), Pinned: c.pinned, Stream: c.req.Stream,
		Unretried: c.routedGroup != "",
	}
	if counter := c.s.tokens; counter != nil {
		call.InputTokens = func() int { return counter.Input(c.in.CallType, c.req.Body, c.in.Body) }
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
			Detail: "invalid JSON body: the request body must be a JSON object", Param: "request_body"}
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
		// the proxy's route checks it before it sends the call (_find_missing_required_body_param), to
		// the deployment the router picked
		c.deployment, c.last = dep, &dep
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
	case hook.CallTypeResponses:
		return "/responses"
	case hook.CallTypeAnthropicMessages:
		return "anthropic_messages"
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
	return nil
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
	for _, k := range proxyOnlyFields {
		delete(body, k)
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
	if c.deployment.Provider == llm.ProviderAzure && c.deployment.API(c.in.CallType) == llm.ProviderOpenAI {
		// what Azure's Responses API refuses, as LiteLLM leaves it out
		azure, err := azureresponses.Request(body, model, c.dropsParams())
		if err != nil {
			return nil, err
		}
		body = azure
	}
	return json.Marshal(body)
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
	start := time.Now()
	resp, err := c.s.gateway.Send(ctx, req)
	c.providerTime += time.Since(start)
	if err == nil {
		return resp, nil
	}
	if se, ok := errors.AsType[*llm.SendError](err); ok {
		c.endpoint, err = se.URL, se.Err
	}
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		if hook.ProxyClass(he.Class) {
			// the proxy's own check, which LiteLLM makes before it routes: no deployment takes it
			return nil, router.Final(err)
		}
		// refused before it was sent: no failure of the deployment
		return nil, router.Unsent(err)
	}
	if _, ok := errors.AsType[*llm.ReadError](err); ok {
		// an answer the gateway reads itself (Bedrock's InvokeModel)
		return nil, c.unread(ctx, err)
	}
	return nil, c.timedOut(unreachable(ctx, c.deployment.Provider, err))
}

// timedOut names whom LiteLLM says timed out, when err is a timeout: the HTTP client of its Converse
// handler, else the provider.
func (c *call) timedOut(err error) error {
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if ok && svc.StatusCode == http.StatusRequestTimeout && c.deployment.API(c.in.CallType) == llm.ProviderBedrockConverse {
		svc.Service = callback.HTTPXHandler
	}
	return err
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

// readAnswer reads the whole body of an answer that is not a stream. It is part of the attempt, as in
// LiteLLM: a failure reading it is the deployment's, for the router to retry.
func (c *call) readAnswer(ctx context.Context, resp *llm.UpstreamResponse) error {
	start := time.Now()
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	c.completionStart = time.Now()
	c.providerTime += c.completionStart.Sub(start)
	if err != nil {
		return c.unread(ctx, err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return nil
}

// unread is the error of an answer whose body could not be read, of the class LiteLLM's handler of the
// provider's API gives a broken connection.
func (c *call) unread(ctx context.Context, err error) error {
	err = unreachable(ctx, c.deployment.Provider, err)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.Class != "APIConnectionError" {
		return c.timedOut(err)
	}
	switch c.deployment.API(c.in.CallType) {
	case llm.ProviderOpenAI, llm.ProviderOpenAIChat:
		svc.Class = "InternalServerError"
		if c.deployment.Provider == llm.ProviderAzure {
			svc.Class = "APIError"
		}
	case llm.ProviderAnthropic:
		svc.Class = "InternalServerError"
		if c.deployment.Provider == llm.ProviderBedrock {
			svc.Class, svc.StatusCode = "ServiceUnavailableError", http.StatusServiceUnavailable
		}
	}
	return svc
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
func providerError(p llm.Provider, resp *llm.UpstreamResponse) *hook.ServiceError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return &hook.ServiceError{
		Service:    string(p),
		StatusCode: resp.StatusCode,
		Message:    errorMessage(body),
		Body:       body,
		Header:     errorHeaders(resp),
	}
}

// providerError is the deployment's error response, which the client gets in the proxy's envelope (see
// openAIError and anthropicError).
func (c *call) providerError(resp *llm.UpstreamResponse) error {
	svc := providerError(c.deployment.Provider, resp)
	raw := svc.Body
	text := string(raw)
	if c.deployment.Provider == llm.ProviderOpenAI && c.in.CallType == hook.CallTypeCompletion {
		text = sdkErrorText(svc.StatusCode, raw)
	}
	svc.Class, svc.StatusCode = llm.MapProviderError(c.deployment.Provider, svc.StatusCode, text)
	openAI := c.in.CallType == hook.CallTypeCompletion || c.in.CallType == hook.CallTypeResponses
	switch {
	case c.sys != nil:
		// LiteLLM maps the provider's error to its exception, which the client gets in the proxy's
		// envelope
		svc.Body, svc.Type = nil, exceptionType(svc.StatusCode)
	case openAI && (c.deployment.Provider == llm.ProviderOpenAI || c.deployment.Provider == llm.ProviderAzure):
		openAIError(svc, c.in.CallType)
	case c.bridge != nil:
		if c.bridge.upstreamError != nil {
			svc.StatusCode, svc.Class, svc.Message = c.bridge.upstreamError(svc.StatusCode, strings.TrimSpace(string(raw)))
		}
		if c.deployment.Provider == llm.ProviderOpenAI || c.deployment.Provider == llm.ProviderAzure {
			openAIError(svc, c.in.CallType)
		} else {
			svc.Code, svc.Body = svc.ProviderCode(), nil
		}
		if c.in.CallType == hook.CallTypeAnthropicMessages {
			svc.Type = messagesbridge.ErrorType(svc.StatusCode)
		}
	}
	if c.deployment.Provider == llm.ProviderAnthropic && c.sys == nil {
		c.anthropicError(svc, raw)
	}
	// a provider that is overloaded: LiteLLM answers it on the OpenAI APIs as OpenAI does
	svc.Overloaded = openAI && svc.StatusCode == statusOverloaded
	if resp.Class != "" {
		// a stream that failed before its first event: the exception LiteLLM raises is unmapped
		svc.Class = resp.Class
	}
	return svc
}

// statusOverloaded is the status of a provider that is overloaded.
const statusOverloaded = 529

// anthropicError makes the error response of Anthropic's API the error LiteLLM's proxy answers it with:
// typed by its status, on the Messages API with the details of Anthropic's. provider_specific_fields
// are what an error not in Anthropic's own format says besides, which a stream of the Responses API
// leaves out.
func (c *call) anthropicError(svc *hook.ServiceError, raw []byte) {
	svc.Body = nil
	messages := c.in.CallType == hook.CallTypeAnthropicMessages
	if messages {
		svc.Type = messagesbridge.ErrorType(svc.StatusCode)
	}
	if svc.StatusCode == statusOverloaded {
		// the exception LiteLLM raises for it, and logs, is a 500's
		svc.Code = "500"
	}
	var envelope struct {
		Type  any `json:"type"`
		Error any `json:"error"`
	}
	_ = json.Unmarshal(raw, &envelope)
	e, _ := envelope.Error.(map[string]any)
	if envelope.Type == "error" {
		if details, ok := e["details"].(map[string]any); ok && messages {
			svc.Details = details
		}
		return
	}
	if _, described := e["message"].(string); described && (messages || !c.req.Stream) {
		_, svc.Fields, _ = openAIErrorFields(raw)
	}
}

// openAIError makes the error response of an OpenAI or Azure OpenAI API the error LiteLLM's proxy
// answers it with, instead of passing it on: the status as its code, the provider's param, and what
// else the provider said, its code included, in provider_specific_fields; a content filter's of Azure
// also carries Azure's error and its inner error (see addContentFilter). The logs keep the code of an
// error whose exception is given its body, but for Azure's Responses API only a content filter's
// (LiteLLM's _keep_logged_error_code).
func openAIError(svc *hook.ServiceError, ct hook.CallType) {
	raw := svc.Body
	azure := svc.Service == string(llm.ProviderAzure)
	detail, fields, flat := openAIErrorFields(raw)
	svc.Param, svc.Type, svc.Code, svc.Body, svc.Fields = relayedText(detail["param"]), "", "", nil, fields
	if raisedWithBody(svc, raw) {
		if t := relayedText(detail["type"]); errorTypeShape.MatchString(t) {
			svc.Type = t
		}
		// the httpx handlers of the Responses API read no code outside an error object
		if code := detail["code"]; code != nil && (ct == hook.CallTypeCompletion || azure && ct != hook.CallTypeResponses || !azure && !flat) {
			svc.Code = fmt.Sprint(code)
		}
	}
	if azure {
		addContentFilter(svc, raw)
	}
}

// sdkErrorText is the text of the error the openai SDK raises for an error response, which LiteLLM reads
// on the Chat Completions API: the status and the body as Python writes it.
func sdkErrorText(status int, raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body any
	if dec.Decode(&body) != nil {
		return cmp.Or(string(bytes.TrimSpace(raw)), fmt.Sprintf("Error code: %d", status))
	}
	return fmt.Sprintf("Error code: %d - %s", status, pytext.Repr(body))
}

// raisedWithBody is whether the exception LiteLLM raises for a provider's error is given the error's
// body, whose type its proxy then answers; the others are typed by their class or status.
func raisedWithBody(svc *hook.ServiceError, raw []byte) bool {
	azure := svc.Service == string(llm.ProviderAzure)
	switch svc.Class {
	case "BadRequestError":
		return !azure || svc.StatusCode != http.StatusUnprocessableEntity
	case "ContentPolicyViolationError":
		return true
	case "ContextWindowExceededError":
		return azure
	case "InternalServerError":
		return !azure
	case "AuthenticationError", "PermissionDeniedError", "NotFoundError":
		return !azure && bytes.Contains(raw, []byte("invalid_request_error")) &&
			!bytes.Contains(raw, []byte("model_not_found")) && !bytes.Contains(raw, []byte("Incorrect API key provided"))
	}
	return false
}

// errorTypeShape is what LiteLLM's proxy takes for an OpenAI error's type (_OPENAI_ERROR_TYPE_SHAPE).
var errorTypeShape = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// relayedText is a text of a provider's error LiteLLM's proxy answers with (_relayable_text).
func relayedText(v any) string {
	s, _ := v.(string)
	if s == "None" {
		return ""
	}
	return strings.TrimSpace(s)
}

// openAIErrorFields are the error object of an OpenAI error body (its error, else the body itself)
// and the provider_specific_fields LiteLLM's proxy answers it with (relayed_provider_specific_fields):
// those the provider declared, else what the object holds besides the OpenAI error's own fields, its
// code when it is not just an HTTP status; nil for none. flat is whether the body has no error object.
func openAIErrorFields(raw []byte) (detail, fields map[string]any, flat bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&detail) != nil {
		return nil, nil, true
	}
	e, wrapped := detail["error"]
	if wrapped {
		detail, _ = e.(map[string]any)
	}
	if declared, ok := detail["provider_specific_fields"].(map[string]any); ok {
		fields = maps.Clone(declared)
	} else {
		_, described := detail["message"].(string)
		fields = map[string]any{}
		for k, v := range detail {
			switch k {
			case "object", "message", "type", "param", "provider_specific_fields":
			case "code":
				if v != nil && v != "" && !isHTTPErrorStatus(v) {
					fields[k] = v
				}
			default:
				if described {
					fields[k] = v
				}
			}
		}
	}
	if len(fields) == 0 {
		fields = nil
	}
	return detail, fields, !wrapped
}

// isHTTPErrorStatus is whether an error's code is an HTTP status of an error, a number or its text
// (LiteLLM's http_error_status).
func isHTTPErrorStatus(code any) bool {
	s := fmt.Sprint(code)
	n, err := strconv.Atoi(s)
	return err == nil && len(s) == 3 && n >= 400 && n < 600
}

// addContentFilter puts Azure's error and its inner error in the fields of a content filter's
// (AzureOpenAIExceptionMapping.create_content_policy_violation_error), whose code the logs keep.
func addContentFilter(svc *hook.ServiceError, raw []byte) {
	if svc.Class != "ContentPolicyViolationError" {
		return
	}
	var body struct {
		Error map[string]any `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	azure := body.Error
	code, _ := azure["code"].(string)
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
func (c *call) complete(ctx context.Context, w Sink, resp *llm.UpstreamResponse, res router.Result) error {
	a := answerOf(res.Deployment, res.Group, resp)
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		// not a JSON object: nothing to check or rewrite, and no answer the router learns from
		c.done(router.Outcome{})
		a.left = res.Remaining(ctx, c.groupOf(res.Group))
		c.answerHeaders(w.Header(), a, false)
		w.Header()["Content-Type"] = resp.Header.Values("Content-Type")
		c.writeHeader(ctx, w, nil, http.StatusOK)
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
	a.left = res.Remaining(ctx, c.groupOf(res.Group))
	c.response, c.whole = body, true
	changed = c.encodeResponseID(body) || changed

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
	c.answerHeaders(w.Header(), a, false)
	w.Header().Set("Content-Type", "application/json")
	c.writeHeader(ctx, w, body, http.StatusOK)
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
	switch {
	case c.req.Stream && (c.served || c.cache.hit):
		// the block ends a stream, answered with the headers of the stream
		c.streamHeader(ctx, w)
		_, _ = w.Write(apiformat.BlockStream(c.in.CallType, resp))
	case c.req.Stream:
		c.blockHeaders(w.Header())
		w.Header().Set("Content-Type", "text/event-stream")
		if c.in.CallType != hook.CallTypeCompletion {
			unbuffered(w.Header())
		}
		c.writeHeader(ctx, w, resp, http.StatusOK)
		_, _ = w.Write(apiformat.BlockStream(c.in.CallType, resp))
	default:
		c.blockHeaders(w.Header())
		out, mErr := json.Marshal(resp)
		if mErr != nil {
			return mErr
		}
		w.Header().Set("Content-Type", "application/json")
		c.writeHeader(ctx, w, resp, http.StatusOK)
		_, _ = w.Write(out)
	}
	w.Flush()
	c.logSuccess(ctx)
	return nil
}

// blockHeaders leaves the headers of a block reply LiteLLM's proxy makes itself: none that tells of
// the call, but its id on the Messages API.
func (c *call) blockHeaders(h http.Header) {
	id := h.Get("x-litellm-call-id")
	for k := range h {
		if strings.HasPrefix(k, "X-Litellm-") {
			delete(h, k)
		}
	}
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		h.Set("x-litellm-call-id", id)
	}
}

// writeHeader sends the status with the hooks' headers.
func (c *call) writeHeader(ctx context.Context, w Sink, resp map[string]any, status int) {
	if c.routedGroup != "" && (c.servedGroup != "" || c.fallbackStarted) {
		// a fallback's answer is not the tier's: LiteLLM tells none of the routing
		for _, k := range routerHeaders {
			w.Header().Del(k)
		}
	}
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
		c.failureHeaders(w.Header(), err)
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
	case c.failedStream != nil:
		// the failure of a stream, answered before its output: LiteLLM answers it with the stream's
		// logging object, which the stream's start gave a breakdown of zeros
		c.streamFailed = true
		setHeaders(w.Header(), cost.StreamHeaders())
		c.answerHeaders(w.Header(), *c.failedStream, true)
	case c.reachedHandler(err):
		setHeaders(w.Header(), cost.FailedHeaders())
		if c.stored() && len(c.failures) > 0 {
			setHeaders(w.Header(), cost.StreamHeaders())
		}
		c.failureHeaders(w.Header(), err)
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
	for k := range p.ModelParameters {
		if v, ok := c.continued[k]; ok {
			// a continuation lowers the output limits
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

// payload is the logging payload of in: without the router's parameters, which the router spent,
// and without the stream flag on a failure, as LiteLLM logs them.
func (c *call) payload(in callback.PayloadInput) *callback.StandardLoggingPayload {
	p := callback.NewPayload(in)
	for _, k := range routerFields {
		delete(p.ModelParameters, k)
	}
	if in.Err != nil {
		p.Stream = false
	}
	return p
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
			RequesterIP: c.in.RequesterIP, NoDeployment: true,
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

// apiBase is where the call was sent, for the log, without a credential in it (llm.SafeURL): none
// when it was refused.
func (c *call) apiBase() string {
	if c.refused {
		return ""
	}
	if c.bridge != nil && c.bridge.logsAPIBase {
		return llm.SafeURL(c.deployment.APIBase)
	}
	return llm.SafeURL(cmp.Or(c.endpoint, c.deployment.APIBase))
}

func badRequest(msg string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: msg}
}
