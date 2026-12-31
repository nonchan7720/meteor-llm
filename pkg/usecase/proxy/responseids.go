package proxy

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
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
	err := c.s.vectorStores.Authorize(c.req.Body, c.req.Auth, c.dropsParams(), c.in.CallType == hook.CallTypeSystemOne, nil)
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
	if c.itemsRefusal, err = c.authorizeNamed(ctx, body, responses, nil); err == nil && c.deployment.StoresResponses() {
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

// notes are what a request names that no record says is its caller's: the answer does not make it the caller's.
type notes struct {
	unproven map[string]bool
	// unprovenHistory is whether the call goes on from what is not known to be the caller's (see responseid.Addressed)
	unprovenHistory bool
	// namesUnproven is whether it names a container that is not, which a call that goes on from it may run in
	namesUnproven bool
	// operators are the containers the operator named, which are among the unproven
	operators map[string]bool
}

func (n *notes) add(o notes) {
	n.unprovenHistory = n.unprovenHistory || o.unprovenHistory
	n.namesUnproven = n.namesUnproven || o.namesUnproven
	n.unproven, n.operators = union(n.unproven, o.unproven), union(n.operators, o.operators)
}

// union is a and what b adds to it; a is not written to.
func union(a, b map[string]bool) map[string]bool {
	if len(b) == 0 {
		return a
	}
	a = maps.Clone(a)
	if a == nil {
		a = map[string]bool{}
	}
	maps.Copy(a, b)
	return a
}

// proven is whether a response made with the notes is made from what is its caller's alone.
func (n *notes) proven() bool { return !n.unprovenHistory && !n.namesUnproven }

// clientHop is the tag of a fallback target of the client's: the notes of its parameters, which are the call's while
// it is sent with one of them.
type clientHop struct{ notes notes }

// attemptsFrom is what every attempt starts with: the notes of the request itself, and once an answer was cut short, those
// of the answer and the items it gave, for the attempts to go on from it.
type attemptsFrom struct {
	notes notes
	items responseid.Output
}

// keepNotes has the attempts from now on start with what there is.
func (c *call) keepNotes() { c.from = &attemptsFrom{c.notes, c.items.Clone()} }

// startNotes has the notes be those the attempts start with and of the client's fallbacks the attempt running with ctx is
// sent with the parameters of: what an earlier attempt named, or saw of an answer the client did not get, is none of
// its.
func (c *call) startNotes(ctx context.Context) {
	if c.from == nil {
		c.keepNotes()
	}
	c.notes, c.items = c.from.notes, c.from.items.Clone()
	at, _ := router.AttemptingOf(ctx)
	for _, t := range at.Tags {
		if h, ok := t.(*clientHop); ok {
			c.add(h.notes)
		}
	}
}

// fieldsOf tells the fields of body, what the attempt running with ctx is sent, that are the operator's, those an auto
// router's tier or a fallback of the config's set, from the client's. params are those a fallback overrides.
func (c *call) fieldsOf(ctx context.Context, body, params map[string]any) (operators, clients map[string]any) {
	operators, clients = map[string]any{}, map[string]any{}
	at, _ := router.AttemptingOf(ctx)
	for k, v := range body {
		_, set := c.tierFields[k]
		if _, overrides := params[k]; overrides {
			_, client := at.Tags[k].(*clientHop)
			set = !client
		}
		if set {
			operators[k] = v
		} else {
			clients[k] = v
		}
	}
	return operators, clients
}

// noteOperators notes what a call names that is the operator's: it is no caller's to be recorded as one's. operators and
// clients are the fields of the call (see fieldsOf), sent what is made of them, and given the texts of the operator's.
func (c *call) noteOperators(operators, clients, sent map[string]any, given map[string]bool) {
	if len(given) == 0 {
		return
	}
	own := responseid.Objects(clients)
	for _, n := range responseid.Objects(sent).Containers {
		if given[n.ID] && !slices.ContainsFunc(own.Containers, func(o responseid.Container) bool { return o.ID == n.ID }) {
			named := map[string]bool{n.ID: true}
			c.add(notes{unproven: named, operators: named, namesUnproven: true})
		}
	}
	for _, id := range responseid.Objects(sent).Files {
		if given[id] && !slices.Contains(own.Files, id) {
			c.add(notes{unproven: map[string]bool{id: true}})
		}
	}
	// the call may run in the container of what it goes on from
	extra, _ := operators["extra_body"].(map[string]any)
	for _, fields := range []map[string]any{operators, extra} {
		if !isEmpty(fields["previous_response_id"]) || !isEmpty(fields["conversation"]) ||
			slices.ContainsFunc(responseid.InputItems(fields["input"]), func(i responseid.InputItem) bool { return i.Reference }) {
			c.add(notes{unprovenHistory: true})
		}
	}
}

func isEmpty(v any) bool { return v == nil || v == "" }

// textsOf are the texts in the fields.
func textsOf(fields map[string]any) map[string]bool {
	texts := map[string]bool{}
	var see func(v any)
	see = func(v any) {
		switch v := v.(type) {
		case string:
			texts[v] = true
		case []any:
			for _, e := range v {
				see(e)
			}
		case map[string]any:
			for _, e := range v {
				see(e)
			}
		}
	}
	see(fields)
	return texts
}

// authorizeHop is authorize for the parameters a fallback of the client's overrides.
func (c *call) authorizeHop(ctx context.Context, t *router.Target) error {
	own := c.notes
	c.notes = notes{}
	err := c.authorizeParams(ctx, t.Params)
	t.Tag = &clientHop{c.notes}
	c.notes = own
	return err
}

func (c *call) authorizeParams(ctx context.Context, params map[string]any) error {
	if c.in.CallType != hook.CallTypeSystemOne {
		if err := c.s.vectorStores.Authorize(params, c.req.Auth, c.dropsParamsWith(params), false, nil); err != nil {
			return err
		}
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
	items, err := c.authorizeNamed(ctx, params, responses, nil)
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
	addressed.Unproven = !c.proven() || c.reads() && addressed.Unproven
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
