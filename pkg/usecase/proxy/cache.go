package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/midstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// WithResponseCache serves a call from store when it was answered before, and stores the answers,
// as LiteLLM's response cache does with its settings; a hit is charged hitShare of the price the
// call would have cost (0, LiteLLM's, charges nothing).
func WithResponseCache(settings responsecache.Settings, store responsecache.Store, hitShare float64) Option {
	return func(s *Proxy) { s.cache = &responseCache{settings: settings, store: store, hitShare: hitShare} }
}

type responseCache struct {
	settings responsecache.Settings
	store    responsecache.Store
	hitShare float64
}

// cacheCall is what a call does with the cache.
type cacheCall struct {
	// key is the call's entry; store is set when its answer is to be stored, for ttl
	key   string
	store bool
	ttl   time.Duration
	// hit is set when the call was served from the cache; bridged when the entry is a chat response
	// its Responses API stream was replayed from through the bridge to Chat Completions
	hit, bridged bool
	// what a hit answers: the response, and as the client gets it, its JSON or its stream's events
	body   map[string]any
	raw    []byte
	events []sse.Event
	// at is the attempt a hit answered
	at router.Attempting
}

// lookUp looks the call up in the cache once the router picked its deployment, as LiteLLM does within
// the router's attempt (the wrapper of the call the attempt makes): a pick that fails, the
// deployment's slot and its rpm come before a hit, and each attempt looks up the request it would
// send (params are what a fallback overrides), of the group it is made on. It reports whether the cache
// holds the attempt's answer, which c.cache then has.
func (c *call) lookUp(ctx context.Context, at router.Result, params map[string]any) (hit bool) {
	c.cache = cacheCall{}
	rc := c.s.cache
	if rc == nil || c.classifies != nil {
		return false
	}
	// a hit is the client's answer already, whose own model it is priced by: nothing translates it
	bridge := c.bridge
	c.bridge = nil
	defer func() {
		if !hit {
			c.bridge = bridge
		}
	}()
	asked := c.askedBody(params)
	controls := responsecache.ReadControls(asked, c.in.Header)
	reads := rc.settings.Reads(c.in.CallType, asked, controls)
	stores := rc.settings.Stores(c.in.CallType, asked, controls)
	if !reads && !stores {
		return false
	}
	requestKey, ok := c.requestCacheKey(at.Group, params)
	if !ok {
		return false
	}
	c.cache = cacheCall{
		key: responsecache.EntryKey(
			responsecache.ResolveNamespace(controls.Namespace, redisNamespace(asked), rc.settings.Namespace),
			c.in.Auth.APIKeyHash, requestKey),
		store: stores, ttl: rc.settings.TTLFor(controls),
	}
	if !reads {
		return false
	}
	raw, found, err := rc.store.Get(ctx, c.cache.key)
	if err != nil {
		// a cache that fails is a miss (async_get_cache)
		slog.WarnContext(ctx, "reading the response cache", "err", err)
		return false
	}
	if !found {
		return false
	}
	var e responsecache.Entry
	if err := json.Unmarshal(raw, &e); err != nil || !e.Fresh(time.Now(), controls.MaxAge) {
		return false
	}
	if c.req.Stream {
		served := c.servedGroup
		if at.Fallbacks > 0 {
			// the replay names the model as a fallback's stream does
			c.servedGroup = at.Group
		}
		events, body, ok := c.replay(e.Response)
		if !ok {
			c.servedGroup = served
			return false
		}
		c.cache.body, c.cache.events = body, events
		c.cache.hit, c.cache.store = true, false
		return true
	}
	if c.in.CallType == hook.CallTypeResponses && cachereplay.IsChatCompletion(e.Response) {
		// a chat response stored for a stream answers only a stream (the stream is part of the key)
		return false
	}
	body, ok := decodeBody(e.Response)
	if !ok || !hasOutput(c.in.CallType, body) {
		return false
	}
	raw = e.Response
	if c.in.CallType == hook.CallTypeResponses && cachereplay.ServedResponse(body) {
		if raw, err = json.Marshal(body); err != nil {
			return false
		}
	}
	c.cache.body, c.cache.raw = body, raw
	c.cache.hit, c.cache.store = true, false
	return true
}

// serveHit answers the call with the hit of the attempt that served it.
func (c *call) serveHit(ctx context.Context, w Sink) error {
	c.completionStart = time.Now()
	c.done(c.asHit(c.answered(c.cache.body)))
	if c.req.Stream {
		return c.serveCachedStream(ctx, w, c.cache.body, c.cache.events)
	}
	return c.serveCached(ctx, w, c.cache.body, c.cache.raw)
}

// asHit is o as the router counts it if a hit of the cache answered the call: like any answer, but
// for the routing strategies, which go by the log of a hit. LiteLLM logs a Responses or Messages one
// without the metadata latency-based routing reads, and under the attempt sent last (see loggedAs);
// and a Chat Completions or Responses answer that is no stream with its model less the provider,
// which is the name of no deployment's usage.
func (c *call) asHit(o router.Outcome) router.Outcome {
	if !c.cache.hit {
		return o
	}
	o.Hit = &router.Hit{Latency: c.in.CallType == hook.CallTypeCompletion}
	if c.req.Stream || c.in.CallType == hook.CallTypeAnthropicMessages {
		if as := c.loggedAs(); as.deployment.ID != "" {
			o.Hit.TokensOf = &as.deployment
		}
	}
	return o
}

// loggedAs is the attempt a hit is logged as: its own on Chat Completions. On the other APIs
// LiteLLM's lookup leaves the call's log as it was, so it is the attempt last sent to a deployment; a
// fallback's hit after none was is logged as the group asked for, with no deployment.
func (c *call) loggedAs() sentAttempt {
	switch {
	case c.in.CallType == hook.CallTypeCompletion:
	case c.sent != nil:
		return *c.sent
	case c.servedGroup != "":
		return sentAttempt{group: c.req.Model}
	}
	return sentAttempt{c.deployment, c.groupOf(c.deployment.ModelName)}
}

// cachedStream is the hit of an attempt that continues a cut stream, as the stream of a deployment.
func (c *call) cachedStream() *llm.UpstreamResponse {
	var b bytes.Buffer
	for _, ev := range c.cache.events {
		b.Write(ev.Raw)
	}
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(&b),
	}
}

func decodeBody(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil {
		return nil, false
	}
	return body, true
}

// replay is the stream a stored response is replayed as, as LiteLLM streams a hit
// (pkg/domain/cachereplay), and the response it carries; false for one that has no output.
func (c *call) replay(stored []byte) ([]sse.Event, map[string]any, bool) {
	var body map[string]any
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		events, err := cachereplay.Messages(stored, c.replayModel())
		if err != nil {
			return nil, nil, false
		}
		asm := apiformat.NewStreamAssembler(c.in.CallType)
		for _, ev := range events {
			asm.Add([]byte(ev.Data))
		}
		body = asm.Response()
		return events, body, hasOutput(c.in.CallType, body)
	}
	if c.in.CallType == hook.CallTypeResponses && cachereplay.IsChatCompletion(stored) {
		return c.replayBridged(stored)
	}
	body, ok := decodeBody(stored)
	if !ok || !hasOutput(c.in.CallType, body) {
		return nil, nil, false
	}
	// the usage the stream carries is priced as LiteLLM prices a replay's: what the provider would
	// have billed
	c.response = body
	var price *float64
	if full, ok := c.fullPrice(); ok {
		price = &full
	}
	// the usage of the hit is the replay's: priced afresh, not as the stored stream was
	c.response = withUsageCost(body, nil)
	if price != nil {
		c.response = withUsageCost(body, *price)
	}
	var events []sse.Event
	var err error
	if c.in.CallType == hook.CallTypeCompletion {
		opts, _ := c.req.Body["stream_options"].(map[string]any)
		events, err = cachereplay.Chat(stored, cachereplay.ChatOptions{
			Model: c.replayModel(), IncludeUsage: opts["include_usage"] == true, Created: time.Now().Unix(), Cost: price,
		})
	} else {
		events, err = cachereplay.Responses(stored, cachereplay.ResponsesOptions{Model: c.replayModel(), Cost: price})
	}
	if err != nil {
		c.response = nil
		return nil, nil, false
	}
	return events, c.response, true
}

// replayBridged is the Responses API stream a stored chat response is replayed as: LiteLLM replays
// it as Chat Completions chunks (cachereplay.Chat) through its Responses bridge's streaming
// iterator, and the proxy writes what the call would have cost into the usage of the last event.
func (c *call) replayBridged(stored []byte) ([]sse.Event, map[string]any, bool) {
	chunks, err := cachereplay.Chat(stored, cachereplay.ChatOptions{IncludeUsage: true, Created: time.Now().Unix()})
	if err != nil {
		return nil, nil, false
	}
	var events []sse.Event
	// the bridge's response id is encoded with the deployment the call was routed to, as the
	// provider's stream's is (LiteLLM's bridge encodes it on a hit as on a miss)
	ids := &streamIDs{c: c}
	emit := func(name string, data []byte) {
		if name != translate.Unsent {
			raw, data := ids.rewrite(sse.Event{Name: name, Data: string(data), Raw: sse.Encode(name, data)})
			events = append(events, sse.Event{Name: name, Data: string(data), Raw: raw})
		}
	}
	out := responsesbridge.NewChatStream(c.req.Body, c.bridgeModel(nil))
	for _, ev := range chunks {
		chunk, ok := decodeBody([]byte(ev.Data))
		if !ok {
			// [DONE]
			continue
		}
		out.Chunk(chunk, emit)
	}
	if err := out.Close(emit); err != nil {
		return nil, nil, false
	}
	asm := apiformat.NewStreamAssembler(c.in.CallType)
	for _, ev := range events {
		asm.Add([]byte(ev.Data))
	}
	body := asm.Response()
	if !hasOutput(c.in.CallType, body) {
		return nil, nil, false
	}
	c.response = body
	if full, ok := c.fullPrice(); ok && len(events) > 0 {
		last := &events[len(events)-1]
		if data, ok := withEventCost([]byte(last.Data), full); ok {
			*last = sse.Event{Name: last.Name, Data: string(data), Raw: sse.Encode(last.Name, data)}
		}
	}
	c.cache.bridged = true
	return events, body, true
}

// withEventCost is a Responses API event with the cost written into the usage of the response it
// carries, as orjson writes a float; ok is false for an event without a usage.
func withEventCost(data []byte, cost float64) ([]byte, bool) {
	ev, ok := decodeBody(data)
	if !ok {
		return nil, false
	}
	resp, _ := ev["response"].(map[string]any)
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return nil, false
	}
	usage["cost"] = json.Number(pytext.OrjsonFloat(cost))
	out, err := translate.Marshal(ev)
	return out, err == nil
}

// serveCachedStream answers a streamed call with the replay of a stored response, which the
// post-call guardrails check as they check a provider's stream.
func (c *call) serveCachedStream(ctx context.Context, w Sink, body map[string]any, events []sse.Event) error {
	c.response, c.whole = body, true
	cs := c.newClientStream(w)
	if err := cs.guard(ctx); err != nil {
		return c.blockOr(ctx, w, err)
	}
	h := w.Header()
	setHeaders(h, cost.StreamHeaders())
	h.Set("content-type", "text/event-stream")
	// what the hit costs is known before it streams (0 unless a hit is charged); LiteLLM's Responses
	// bridge, which a chat response is replayed through, tells none
	if !c.cache.bridged {
		h.Set("x-litellm-response-cost", "0.0")
	}
	if priced, ok := c.cost(); ok && priced.Cost != 0 {
		h.Set("x-litellm-response-cost", pytext.FloatRepr(priced.Cost))
	}
	h.Set("x-litellm-cache-key", c.cache.key)
	if !c.stream.started {
		// else a keepalive of a stream that failed before output did
		c.writeHeader(ctx, w, nil, nil, http.StatusOK)
	}
	for _, ev := range c.keepalivesFirst(events) {
		if _, err := w.Write(ev.Raw); err != nil {
			break
		}
	}
	w.Flush()
	c.log(ctx, nil)
	return nil
}

// keepalivesFirst orders a replayed Messages API stream as LiteLLM's proxy sends it, frame by
// frame: while a retry or a fallback could still take over from the attempt the hit answered, the
// frames are held until one has output, and a ping that comes meanwhile goes out at once; so does the
// message_start the stream begins with when only a retry could.
func (c *call) keepalivesFirst(events []sse.Event) []sse.Event {
	if c.in.CallType != hook.CallTypeAnthropicMessages || !c.cache.at.Recoverable {
		return events
	}
	startsLive := c.cache.at.RetryOnly && c.req.Body["thread"] == nil
	var out, held []sse.Event
	var progress midstream.Progress
	for _, ev := range events {
		progress.See(c.in.CallType, []byte(ev.Data))
		switch {
		case progress.Output():
			out = append(append(out, held...), ev)
			held = nil
		case isPing([]byte(ev.Data)), startsLive && len(held) == 0 && ev.Name == "message_start":
			out = append(out, ev)
		default:
			held = append(held, ev)
		}
	}
	return append(out, held...)
}

// storeStream keeps what a stream that ended well answered: the response it assembled, or the
// frames of a Messages API stream, as LiteLLM stores them (in the order the provider sent them).
func (c *call) storeStream(ctx context.Context, frames []string, chat map[string]any) {
	if !c.cache.store || !hasOutput(c.in.CallType, c.response) {
		return
	}
	var value []byte
	var err error
	switch {
	case c.in.CallType == hook.CallTypeResponses && chat != nil:
		// a stream the Responses bridge served from Chat Completions: the chat response its stream
		// wrapper assembled
		value, err = json.Marshal(chat)
	case c.in.CallType == hook.CallTypeAnthropicMessages:
		value, err = json.Marshal(map[string]any{cachereplay.MessagesEventsKey: frames})
	default:
		value, err = json.Marshal(c.response)
	}
	if err != nil {
		return
	}
	c.storeEntry(ctx, responsecache.NewEntry(time.Now(), value))
}

// serveCached answers the call with a stored response, which the post-call hooks check as they
// check an answer of the provider's.
func (c *call) serveCached(ctx context.Context, w Sink, body map[string]any, raw []byte) error {
	// the stored answer names the model that answered: the client gets the one it asked for, as
	// the call that stored it did (_override_openai_response_model)
	changed := false
	if model, named := body["model"]; named && model != c.req.Model && c.answersAsAsked() {
		c.answeredModel, _ = model.(string)
		body["model"] = c.req.Model
		changed = true
	}
	c.response, c.whole = body, true
	raw, err := c.postCall(ctx, w, body, raw, changed)
	if err != nil {
		return err
	}
	h := w.Header()
	c.costHeaders(h)
	h.Set("x-litellm-cache-key", c.cache.key)
	h.Set("content-type", "application/json")
	c.writeHeader(ctx, w, nil, body, http.StatusOK)
	_, _ = w.Write(raw)
	c.logSuccess(ctx)
	return nil
}

// postCall runs the post-call guardrails and hooks on the response, and returns what the client
// gets: raw unless they changed it, or changed is set.
func (c *call) postCall(ctx context.Context, w Sink, body map[string]any, raw []byte, changed bool) ([]byte, error) {
	postCall := c.s.guardrailsFor(c.req, guardrail.PostCall)
	for _, g := range postCall {
		if err := apiformat.GuardResponse(ctx, g, c.req, body, guardrail.PostCall); err != nil {
			return nil, c.blockOr(ctx, w, err)
		}
	}
	hooks := callback.HooksOf[hook.PostCallSuccessHook](c.s.callbacks)
	for _, h := range hooks {
		if err := h.PostCallSuccess(ctx, c.req, body); err != nil {
			return nil, c.blockOr(ctx, w, err)
		}
	}
	if changed || len(postCall) > 0 || len(hooks) > 0 {
		return json.Marshal(body)
	}
	return raw, nil
}

// storeAnswer keeps the answer the client gets (before the post-call hooks run), when the call is
// to be stored and the answer has output, without holding the call up (async_set_cache).
func (c *call) storeAnswer(ctx context.Context, body map[string]any, raw []byte) {
	if !c.cache.store || !hasOutput(c.in.CallType, body) {
		return
	}
	c.storeEntry(ctx, responsecache.NewEntry(time.Now(), raw))
}

func (c *call) storeEntry(ctx context.Context, e responsecache.Entry) {
	value, err := json.Marshal(e)
	if err != nil {
		return
	}
	key, ttl, store := c.cache.key, c.cache.ttl, c.s.cache.store
	ctx = context.WithoutCancel(ctx)
	go func() {
		if err := store.Set(ctx, key, value, ttl); err != nil {
			slog.WarnContext(ctx, "writing the response cache", "err", err)
		}
	}()
}

// hasOutput reports whether a response says anything, which LiteLLM requires of one it stores or
// serves: a choice with a message, an output item, a content block.
func hasOutput(ct hook.CallType, body map[string]any) bool {
	switch ct {
	case hook.CallTypeCompletion:
		choices, _ := body["choices"].([]any)
		for _, ch := range choices {
			m, _ := ch.(map[string]any)
			msg, _ := m["message"].(map[string]any)
			if s, _ := msg["content"].(string); s != "" || msg["tool_calls"] != nil || msg["function_call"] != nil {
				return true
			}
		}
		return false
	case hook.CallTypeResponses:
		output, _ := body["output"].([]any)
		return len(output) > 0
	case hook.CallTypeAnthropicMessages:
		content, _ := body["content"].([]any)
		return len(content) > 0
	}
	return false
}

// cacheHitLog marks the log of a call served from the cache as LiteLLM's: a hit, its key (not for a
// stream, nor on the Messages API), the price the call would have cost, and the id of the response
// it served with the time of the hit.
func (c *call) cacheHitLog(p *callback.StandardLoggingPayload) {
	if !c.cache.hit {
		return
	}
	p.CacheHit = new(true)
	if !c.req.Stream && c.in.CallType != hook.CallTypeAnthropicMessages {
		p.CacheKey = new(c.cache.key)
		p.HiddenParams.CacheKey = p.CacheKey
	}
	full, priced := c.fullPrice()
	if priced {
		p.SavedCacheCost = full
	}
	if as := c.loggedAs(); as.deployment.ID != c.deployment.ID {
		p.ModelID, p.Model = as.deployment.ID, c.deployment.UpstreamModel
		if as.deployment.ID != "" {
			p.Model = as.deployment.Model()
		}
		p.HiddenParams.LiteLLMModelName = callback.OptionalString(p.Model)
		if as.deployment.ID == "" {
			p.HiddenParams.LiteLLMModelName = ""
			if c.req.Stream && c.in.CallType == hook.CallTypeAnthropicMessages {
				p.Model = c.deployment.Model()
			}
		}
		if as.deployment.ModelName != c.deployment.ModelName {
			p.ModelGroup = as.group
		}
	}
	// a hit is logged with no model parameters (the cached response's call sent none), and a Chat
	// Completions or Responses hit, through response_metadata, with the model get_llm_provider
	// leaves: without its provider
	clear(p.ModelParameters)
	if c.req.Stream {
		// a replayed stream is logged as the stream wrapper logs it: the deployment's model, and on the
		// Responses API a breakdown the discount and margin did not run on: the stored response tells
		// its cost, if it had one (but for a chat response replayed through the bridge, which logs as
		// the bridge's stream)
		if c.in.CallType == hook.CallTypeResponses && !c.cache.bridged && p.CostBreakdown != nil && c.s.cache.hitShare == 0 && priced {
			p.CostBreakdown.Unadjusted = true
		}
		return
	}
	if c.in.CallType != hook.CallTypeAnthropicMessages && c.deployment.UpstreamModel != "" {
		p.HiddenParams.LiteLLMModelName = callback.OptionalString(c.deployment.UpstreamModel)
	}
	if id, _ := c.response["id"].(string); id != "" {
		p.ID = id + "_cache_hit" + pytext.FloatRepr(float64(time.Now().UnixMicro())/1e6)
	}
}

// fullPrice is what the call's response would have cost had the provider answered it.
func (c *call) fullPrice() (float64, bool) {
	r, ok := c.recordOf(c.response, true)
	if !ok {
		return 0, false
	}
	r.Charge = nil
	priced, ok := cost.Pricer{Map: c.s.costs, Adjustments: c.s.adjustments}.Price(r)
	return priced.Cost, ok
}

// hitShare is the share of its price a call served from the cache is charged, nil for any other.
func (c *call) hitShare() *float64 {
	if !c.cache.hit {
		return nil
	}
	share := c.s.cache.hitShare
	return &share
}
