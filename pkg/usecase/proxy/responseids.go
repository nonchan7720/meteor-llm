package proxy

import (
	"bytes"
	"maps"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

// WithResponseIDSecurity has the callers address only the stored responses s lets them, by the ids it
// makes. Without it every caller may address every response.
func WithResponseIDSecurity(s *responseid.Security) Option {
	return func(p *Proxy) { p.responseIDs = s }
}

// authorizeResponses refuses a Responses call that continues, or compares with, a response its caller may
// not address (see responseid.Security), and keeps one that continues a response on its deployment.
func (c *call) authorizeResponses() (err error) {
	if c.in.CallType != hook.CallTypeResponses {
		return nil
	}
	body := c.req.Body
	if err := c.s.responseIDs.AuthorizeComparison(body, c.req.Auth); err != nil {
		return err
	}
	prev, _ := body["previous_response_id"].(string)
	if prev == "" {
		return nil
	}
	if c.addressed, err = c.s.responseIDs.Authorize(prev, c.req.Auth); err != nil {
		return err
	}
	c.continues(c.addressed.ID)
	return nil
}

// continues sends the call after the response prev. Its id names the deployment that holds the
// conversation: the call stays on it when it is in the model group asked for, as LiteLLM's router pins
// it.
func (c *call) continues(prev string) {
	d, ok := llm.DecodeResponseID(prev)
	if !ok {
		c.req.Body["previous_response_id"] = prev
		return
	}
	if pinned, ok := c.deployments().FindByID(d.ModelID); ok {
		c.holder = &pinned
		if pinned.ModelName == c.req.Model {
			c.deployment, c.pinned = pinned, pinned.ID
		}
	}
	c.req.Body["previous_response_id"] = d.ResponseID
}

// comparesUpstream names the response body compares with as its provider does, where LiteLLM does so: on
// OpenAI, for a response of OpenAI's (_prompt_cache_options_with_original_comparison_id). The options are
// those of extra_body when it has any, which are the ones authorized.
func (c *call) comparesUpstream(body map[string]any) {
	const field = "prompt_cache_options"
	if extra, _ := body["extra_body"].(map[string]any); extra != nil {
		if options, overrides := extra[field]; overrides {
			body[field] = options
			extra = maps.Clone(extra)
			delete(extra, field)
			body["extra_body"] = extra
			if len(extra) == 0 {
				delete(body, "extra_body")
			}
		}
	}
	options, _ := body[field].(map[string]any)
	id, _ := options["comparison_response_id"].(string)
	d, ok := llm.DecodeResponseID(id)
	if !ok || c.deployment.Provider != llm.ProviderOpenAI || d.Provider != string(llm.ProviderOpenAI) ||
		llm.EncodeResponseID(d.Provider, d.ModelID, d.ResponseID) != id {
		return
	}
	options = maps.Clone(options)
	options["comparison_response_id"] = d.ResponseID
	body[field] = options
}

// advertise is the id the client gets for the response the router made id for, and the one it is logged
// with.
func (c *call) advertise(id string) (sent, logged string) {
	c.encodedID = id
	return c.s.responseIDs.Advertise(id, c.addressed, c.req.Auth)
}

// advertiseAnswer gives body, a whole answer of the Responses API, the id the client gets, and returns
// the one it is logged with; ok is false for a body without an id of the router's.
func (c *call) advertiseAnswer(body map[string]any) (logged string, ok bool) {
	id, _ := body["id"].(string)
	if c.in.CallType != hook.CallTypeResponses || id == "" {
		return "", false
	}
	body["id"], logged = c.advertise(id)
	return logged, true
}

// advertiseStored is stored, an answer the cache kept with the id the router made, with the id the client
// gets.
func (c *call) advertiseStored(stored []byte) []byte {
	body, _ := decodeBody(stored)
	id, _ := body["id"].(string)
	if c.in.CallType != hook.CallTypeResponses || id == "" {
		return stored
	}
	sent, _ := c.advertise(id)
	return bytes.ReplaceAll(stored, quoted(id), quoted(sent))
}

// encoded is resp, the call's response, with the id the router made: the cache keeps it for the client's
// later calls, each of which gets an id of its own.
func (c *call) encoded(resp map[string]any) map[string]any {
	if id, _ := resp["id"].(string); id == "" || c.encodedID == "" || id == c.encodedID {
		return resp
	}
	resp = maps.Clone(resp)
	resp["id"] = c.encodedID
	return resp
}
