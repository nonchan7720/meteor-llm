package proxy

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

// requestCacheKey is the call's key as LiteLLM computes it (responsecache.Key), false for a call
// that is not cached. LiteLLM keys the request its pre-call hooks leave: a body they changed is
// keyed as it is now, its fields in Go's order rather than the client's.
func (c *call) requestCacheKey() (string, bool) {
	if c.req.Stream {
		// a stream is replayed once the replay is ported
		return "", false
	}
	body := c.in.Body
	if c.bodyChanged() {
		changed, err := json.Marshal(c.req.Body)
		if err != nil {
			return "", false
		}
		body = changed
	}
	key, err := responsecache.Key(responsecache.Request{
		CallType: c.in.CallType, Body: body, ModelGroup: c.req.Model,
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
