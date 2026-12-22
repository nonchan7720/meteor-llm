package proxy

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

// askedBody is the request an attempt asks for: the client's as the pre-call hooks leave it, or the
// one that continues a cut stream, with the params a fallback overrides.
func (c *call) askedBody(params map[string]any) map[string]any {
	body := c.req.Body
	if c.continued != nil {
		body = c.continued
	}
	if len(params) > 0 {
		body = maps.Clone(body)
		maps.Copy(body, params)
	}
	return body
}

// requestCacheKey is the key of an attempt on group with the params a fallback overrides, as LiteLLM
// computes it (responsecache.Key), false for one that is not cached. LiteLLM keys the request its
// pre-call hooks leave: a body they changed, or that continues a cut stream, is keyed as it is now,
// its fields in Go's order rather than the client's, as the params are.
func (c *call) requestCacheKey(group string, params map[string]any) (string, bool) {
	body := c.in.Body
	if now := c.askedBody(nil); c.continued != nil || c.bodyChanged() {
		changed, err := json.Marshal(now)
		if err != nil {
			return "", false
		}
		body = changed
	}
	if group == c.routedGroup {
		// LiteLLM names an auto router's call by the router
		group = c.req.Model
	}
	var overrides []byte
	if len(params) > 0 {
		b, err := json.Marshal(params)
		if err != nil {
			return "", false
		}
		overrides = b
	}
	key, err := responsecache.Key(responsecache.Request{
		CallType: c.in.CallType, Body: body, ModelGroup: group, Overrides: overrides,
		// the deployments' litellm_params set none of the parameters LiteLLM keys on
		SupportsStreamOptions: c.groupTakesStreamOptions(),
	})
	return key, err == nil
}

// bodyChanged reports whether the pre-call hooks changed the client's body.
func (c *call) bodyChanged() bool {
	dec := json.NewDecoder(bytes.NewReader(c.in.Body))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return true
	}
	return !reflect.DeepEqual(body, c.req.Body)
}

// groupTakesStreamOptions is LiteLLM's model_deployments_support_stream_options: whether every
// deployment of the call's model group takes stream_options.
func (c *call) groupTakesStreamOptions() bool {
	found := false
	for _, d := range c.s.deployments.All() {
		if d.ModelName != c.req.Model {
			continue
		}
		found = true
		if !d.TakesStreamOptions() {
			return false
		}
	}
	return found
}

// redisNamespace is the request metadata's redis_namespace, the namespace LiteLLM takes after the
// request's cache.namespace.
func redisNamespace(body map[string]any) string {
	for _, field := range []string{"metadata", "litellm_metadata"} {
		if m, ok := body[field].(map[string]any); ok {
			if ns, ok := m["redis_namespace"].(string); ok && ns != "" {
				return ns
			}
		}
	}
	return ""
}
