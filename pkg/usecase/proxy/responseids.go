package proxy

import (
	"bytes"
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

// authorizeResponses refuses a Responses call that continues, or compares with, a response its caller may
// not address (see responseid.Security), and keeps one that continues a response on its deployment. What
// extra_body names is checked as well: a provider, or the gateway it is, lays it over the request.
func (c *call) authorizeResponses(ctx context.Context) (err error) {
	if c.in.CallType != hook.CallTypeResponses {
		return nil
	}
	body := c.req.Body
	if err := c.s.responseIDs.AuthorizeComparison(body, c.req.Auth); err != nil {
		return err
	}
	c.addressed, err = c.authorizeFields(body)
	if err != nil {
		return err
	}
	if c.addressed.ID != "" {
		c.continues(c.addressed.ID)
	}
	// a deployment of another API stores no items: its translation leaves the references out
	if c.itemsRefusal = c.authorizeItems(ctx, body); c.deployment.StoresResponses() {
		return c.itemsRefusal
	}
	return nil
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
	}
	return addressed, err
}

// authorizeHop is authorizeResponses for the parameters a fallback of the client's overrides.
func (c *call) authorizeHop(ctx context.Context, params map[string]any) error {
	if c.in.CallType != hook.CallTypeResponses {
		return nil
	}
	if err := c.s.responseIDs.AuthorizeComparison(params, c.req.Auth); err != nil {
		return err
	}
	if _, err := c.authorizeFields(params); err != nil {
		return err
	}
	return c.authorizeItems(ctx, params)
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
