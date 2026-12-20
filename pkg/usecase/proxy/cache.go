package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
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
	// hit is set when the call was served from the cache
	hit bool
}

// lookUp serves the call from the cache when it holds the call's answer, as LiteLLM looks it up
// once the call is routed and its pre-call hooks ran; served reports whether it did.
func (c *call) lookUp(ctx context.Context, w Sink) (served bool, err error) {
	rc := c.s.cache
	if rc == nil {
		return false, nil
	}
	controls := responsecache.ReadControls(c.req.Body, c.in.Header)
	reads := rc.settings.Reads(c.in.CallType, c.req.Body, controls)
	stores := rc.settings.Stores(c.in.CallType, c.req.Body, controls)
	if !reads && !stores {
		return false, nil
	}
	requestKey, ok := c.requestCacheKey()
	if !ok {
		return false, nil
	}
	c.cache = cacheCall{
		key: responsecache.EntryKey(
			responsecache.ResolveNamespace(controls.Namespace, redisNamespace(c.req.Body), rc.settings.Namespace),
			c.in.Auth.APIKeyHash, requestKey),
		store: stores, ttl: rc.settings.TTLFor(controls),
	}
	if !reads {
		return false, nil
	}
	raw, found, err := rc.store.Get(ctx, c.cache.key)
	if err != nil {
		// a cache that fails is a miss (async_get_cache)
		slog.WarnContext(ctx, "reading the response cache", "err", err)
		return false, nil
	}
	if !found {
		return false, nil
	}
	var e responsecache.Entry
	if err := json.Unmarshal(raw, &e); err != nil || !e.Fresh(time.Now(), controls.MaxAge) {
		return false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(e.Response))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || !hasOutput(c.in.CallType, body) {
		return false, nil
	}
	c.cache.hit, c.cache.store = true, false
	return true, c.serveCached(ctx, w, body, e.Response)
}

// serveCached answers the call with a stored response, which the post-call hooks check as they
// check an answer of the provider's.
func (c *call) serveCached(ctx context.Context, w Sink, body map[string]any, raw []byte) error {
	c.completionStart = time.Now()
	c.response, c.whole = body, true
	raw, err := c.postCall(ctx, w, body, raw, false)
	if err != nil {
		return err
	}
	h := w.Header()
	c.costHeaders(h)
	h.Set("x-litellm-cache-key", c.cache.key)
	h.Set("content-type", "application/json")
	// the router served the call at once (LiteLLM's lookup is within its first attempt)
	h.Set("x-litellm-attempted-retries", "0")
	h.Set("x-litellm-attempted-fallbacks", "0")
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
	if full, ok := c.fullPrice(); ok {
		p.SavedCacheCost = full
	}
	// a hit is logged with no model parameters (the cached response's call sent none), and a Chat
	// Completions or Responses hit, through response_metadata, with the model get_llm_provider
	// leaves: without its provider
	clear(p.ModelParameters)
	if c.in.CallType != hook.CallTypeAnthropicMessages && c.deployment.UpstreamModel != "" {
		p.HiddenParams.LiteLLMModelName = callback.OptionalString(c.deployment.UpstreamModel)
	}
	if id, _ := c.response["id"].(string); id != "" {
		p.ID = id + "_cache_hit" + pytext.FloatRepr(float64(time.Now().UnixMicro())/1e6)
	}
}

// fullPrice is what the call's response would have cost had the provider answered it.
func (c *call) fullPrice() (float64, bool) {
	r, ok := c.record(c.response)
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
