package proxy

import (
	"bytes"
	"cmp"
	"context"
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

// WithVectorStores has v decide which vector stores of the providers the callers may name. Without it a virtual key
// may name those it lists.
func WithVectorStores(v responseid.VectorStores) Option {
	return func(p *Proxy) { p.vectorStores = v }
}

// authorizeGrants refuses a call that names a vector store its caller's key does not list, as a key that did not
// authenticate: before the hooks and the model's lookup, and with no call id to tell. A fallback's parameters are
// checked with authorizeHop.
func (c *call) authorizeGrants(w Sink) error {
	err := c.s.vectorStores.Authorize(c.req.Body, c.req.Auth, c.dropsParams())
	if err != nil {
		c.refused = true
		w.Header().Del("x-litellm-call-id")
	}
	return err
}

// authorize refuses a call that names what its caller may not have (see responseid.Security): a response a Responses
// call continues, or compares with, an item, a container, or a file that was made for others. It keeps a call that
// continues a response on its deployment. What extra_body names is checked as well: a provider, or the gateway it
// is, lays it over the request.
func (c *call) authorize(ctx context.Context) (err error) {
	body, responses := c.req.Body, c.in.CallType == hook.CallTypeResponses
	if responses {
		if err := c.s.responseIDs.AuthorizeComparison(body, c.req.Auth); err != nil {
			return err
		}
		if c.addressed, err = c.authorizeFields(body); err != nil {
			return err
		}
		if c.addressed.ID != "" {
			c.continues(c.addressed.ID)
		}
	}
	// a deployment of another API stores no items: its translation leaves the references out
	if c.itemsRefusal, err = c.authorizeNamed(ctx, body, responses); err == nil && c.deployment.StoresResponses() {
		return c.itemsRefusal
	}
	return err
}

// authorizeFields authorizes the response the fields of a Responses request continue, names it in them as
// its provider does, and returns it: the one of their extra_body when that names one. It leaves nothing in
// extra_body that could hide an id from the check: neither an extra_body of its own nor one that is no object,
// which LiteLLM sends nowhere.
func (c *call) authorizeFields(fields map[string]any) (addressed responseid.Addressed, err error) {
	if addressed, err = c.authorizePrevious(fields); err != nil {
		return addressed, err
	}
	extra, ok := fields["extra_body"].(map[string]any)
	if !ok {
		delete(fields, "extra_body")
		return addressed, nil
	}
	extra = maps.Clone(extra)
	delete(extra, "extra_body")
	if fields["extra_body"] = extra; len(extra) == 0 {
		delete(fields, "extra_body")
	}
	if conversation := extra["conversation"]; conversation != nil {
		// the proxy makes no conversations: whose one is, it cannot tell
		if _, err := c.s.responseIDs.Authorize("", c.req.Auth); err != nil {
			return addressed, err
		}
		c.unprovenHistory = true
	}
	if _, overrides := extra["prompt_cache_options"]; overrides {
		// not authorized, as it is not sent: a fallback's extra_body must not bring it back
		delete(fields, "prompt_cache_options")
	}
	if _, overrides := extra["previous_response_id"]; overrides {
		return c.authorizePrevious(extra)
	}
	return addressed, nil
}

func (c *call) authorizePrevious(fields map[string]any) (responseid.Addressed, error) {
	prev, _ := fields["previous_response_id"].(string)
	if prev == "" {
		return responseid.Addressed{}, nil
	}
	addressed, err := c.s.responseIDs.Authorize(prev, c.req.Auth)
	if err == nil {
		fields["previous_response_id"] = llm.OriginalResponseID(addressed.ID)
		c.unprovenHistory = c.unprovenHistory || !c.s.responseIDs.Proven(addressed, c.req.Auth)
	}
	return addressed, err
}

// authorizeHop is authorize for the parameters a fallback of the client's overrides.
func (c *call) authorizeHop(ctx context.Context, params map[string]any) error {
	if err := c.s.vectorStores.Authorize(params, c.req.Auth, c.dropsParamsWith(params)); err != nil {
		return err
	}
	responses := c.in.CallType == hook.CallTypeResponses
	if responses {
		if err := c.s.responseIDs.AuthorizeComparison(params, c.req.Auth); err != nil {
			return err
		}
		if _, err := c.authorizeFields(params); err != nil {
			return err
		}
	}
	items, err := c.authorizeNamed(ctx, params, responses)
	return cmp.Or(err, items)
}

// continues keeps the call that continues the response prev on the deployment that holds the
// conversation, which its id names, when that is in the model group asked for and the router's
// responses_api_deployment_check pins it.
func (c *call) continues(prev string) {
	d, ok := llm.DecodeResponseID(prev)
	if !ok {
		return
	}
	if pinned, ok := c.deployments().FindByID(d.ModelID); ok {
		c.holder = &pinned
		if pinned.ModelName == c.req.Model && c.s.router.PinsResponses(c.req.Model) {
			c.deployment, c.pinned = pinned, pinned.ID
		}
	}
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
	addressed := c.addressed
	addressed.Unproven = c.unprovenHistory || c.namesUnproven || c.reads() && addressed.Unproven
	return c.s.responseIDs.Advertise(id, addressed, c.req.Auth)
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
