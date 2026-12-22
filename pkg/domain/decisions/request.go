package decisions

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Body is a client's System One request body, its members in the client's order.
type Body struct {
	fields object
}

// ParseBody reads a request body. It must be a JSON object: anything else fails the request (400,
// as LiteLLM's endpoint refuses a body that is no dict of JSON values).
func ParseBody(data []byte) (*Body, error) {
	v, err := decode(data)
	if err != nil {
		return nil, badRequest(invalidRequestPrefix + "the body is not JSON")
	}
	o, ok := v.(object)
	if !ok {
		return nil, badRequest(invalidRequestPrefix + "the body must be a JSON object, got " + kind(v))
	}
	return &Body{fields: o}, nil
}

// With is b with params laid over its members, as LiteLLM's router lays a fallback's parameters
// over the call's (kwargs.update): a member b has keeps its place, a new one goes last, in the
// order of their names. params was decoded without the order of its objects, which have their
// members in Go's order (sorted). b is not changed.
func (b *Body) With(params map[string]any) (*Body, error) {
	if len(params) == 0 {
		return b, nil
	}
	fields := b.fields
	for _, k := range slices.Sorted(maps.Keys(params)) {
		raw, err := json.Marshal(params[k])
		if err != nil {
			return nil, badRequest(invalidRequestPrefix + "the fallback's " + k + " is not JSON")
		}
		v, err := decode(raw)
		if err != nil {
			return nil, badRequest(invalidRequestPrefix + "the fallback's " + k + " is not JSON")
		}
		fields = fields.with(k, v)
	}
	return &Body{fields: fields}, nil
}

// Model is the body's model, if it is a string.
func (b *Body) Model() (string, bool) {
	s, ok := b.fields.value("model").(string)
	return s, ok
}

// CheckBeforeRouting is the check LiteLLM's endpoint makes before it routes the call
// (_fields_checked_before_routing, then DecisionsRequestBody): the state and the questions.
// safety_identifier, prompt_cache_key, prompt_cache_options, images, assets, audio and videos wait
// for Validate, and every other member is allowed. A failure is a 400 BadRequestError, which
// LiteLLM's logs do not record.
func (b *Body) CheckBeforeRouting() error {
	var is issues
	checkState(&is, b.fields.value("state"), has(b.fields, "state"))
	q, present := b.fields.get("questions")
	checkQuestions(&is, q, present)
	if len(is) > 0 {
		return is.invalid()
	}
	return nil
}

func has(o object, key string) bool {
	_, ok := o.get(key)
	return ok
}

// loggedFields are the request fields LiteLLM logs as the call's messages, in its order
// (SystemOneRequestFields).
var loggedFields = []string{"state", "questions", "images", "assets", "audio", "videos"}

// LogContent is the content of the one message LiteLLM logs for a System One call
// (log_caller_request): json.dumps of the request fields the client sent, as it sent them, less
// those that are null, [] or {}. The message is {"role": "user", "content": LogContent()}; LiteLLM
// records it once the call is routed, before Validate's checks, so a call they refuse logs it too.
func (b *Body) LogContent() string {
	var o object
	for _, k := range loggedFields {
		v := b.fields.value(k)
		switch x := v.(type) {
		case nil:
			continue
		case []any:
			if len(x) == 0 {
				continue
			}
		case object:
			if len(x) == 0 {
				continue
			}
		}
		o = append(o, member{k, v})
	}
	return string(pyDumps.encode(o))
}

// Options are what Validate needs of the call besides its body.
type Options struct {
	// Deployment is the deployment the call was routed to.
	Deployment Deployment
	// ExtraHeaders is the extra_headers the call carries (a decoded JSON value, a json.RawMessage
	// or nil): the body's extra_headers when the body has the member, whatever its value (null and
	// {} too, which send none), else the deployment's litellm_params.extra_headers, as LiteLLM's
	// router lays the call's parameters over the deployment's. See ExtraHeaders.
	ExtraHeaders any
	// ClientHeaders are the client's request headers; their typesafe-danger-zone-* ones go to a
	// typesafe deployment (DangerZoneHeaders).
	ClientHeaders http.Header
	// DropParams is drop_params: litellm_settings' or the call's (the body's or the deployment's).
	DropParams bool
}

// Request is a validated System One request.
type Request struct {
	opts      Options
	headers   []Header
	support   support
	state     any
	questions []question
	images    []any
	assets    object
	audio     []any
	videos    []any
	// safetyIdentifier is the client's, kept when DropParams is off
	safetyIdentifier *string
}

// Validate is LiteLLM's check of a routed System One call (asystemone and prepare_call), in its
// order, each step failing alone: a body with input is refused (it is the OpenAI Decisions
// format); then the extra headers (ExtraHeaders), safety_identifier (a string or null), images,
// assets, and last the whole body (state, questions, audio, videos). With DropParams, images and
// assets that are malformed, safety_identifier, and audio and videos the deployment does not take
// are left out before they are checked. A failure is a 400 BadRequestError.
//
// LiteLLM checks the API key next (an AuthenticationError when the deployment has none), then
// Prepare's parameters.
func (b *Body) Validate(opts Options) (*Request, error) {
	if has(b.fields, "input") {
		return nil, badRequest("A System One request has no input: send state (input is the OpenAI Decisions format, which this endpoint does not take)")
	}
	extra, err := ExtraHeaders(opts.ExtraHeaders, opts.DropParams)
	if err != nil {
		return nil, err
	}
	r := &Request{opts: opts, headers: extra}
	if opts.Deployment.Provider == ProviderTypeSafe {
		r.headers = MergeHeaders(extra, DangerZoneHeaders(opts.ClientHeaders))
	}
	r.support = resolveSupport(opts.Deployment, r.headers)
	drop := opts.DropParams

	var is issues
	switch s := b.fields.value("safety_identifier").(type) {
	case nil:
	case string:
		if !drop {
			r.safetyIdentifier = &s
		}
	default:
		if !drop {
			is.add("safety_identifier", "expected a string, got "+kind(s))
			return nil, is.invalid()
		}
	}

	if r.images, err = requestImages(b.fields.value("images"), drop); err != nil {
		return nil, err
	}
	if r.assets, err = requestAssets(b.fields.value("assets"), drop); err != nil {
		return nil, err
	}

	audio, videos := b.fields.value("audio"), b.fields.value("videos")
	if drop && (!truthy(audio) || !r.support.audio) {
		audio = nil
	}
	if drop && (!truthy(videos) || !r.support.videos) {
		videos = nil
	}
	r.audio = checkClips(&is, "audio", audio, maxAudioClips, audioURL, audioType, "audio")
	r.videos = checkClips(&is, "videos", videos, maxVideoClips, videoURL, videoType, "video")
	state, hasState := b.fields.get("state")
	checkState(&is, state, hasState)
	q, hasQuestions := b.fields.get("questions")
	r.questions = checkQuestions(&is, q, hasQuestions)
	if len(is) > 0 {
		return nil, is.invalid()
	}
	r.state = state
	return r, nil
}

// requestImages is the images of a call (_request_images): validated, or with drop the
// well-formed ones.
func requestImages(v any, drop bool) ([]any, error) {
	if drop {
		a, _ := v.([]any)
		var out []any
		for _, e := range a {
			var is issues
			if checkImage(&is, "", e); len(is) == 0 {
				out = append(out, e)
			}
		}
		return out, nil
	}
	if v == nil {
		return nil, nil
	}
	a, ok := v.([]any)
	if !ok {
		return nil, issues{{"images", "expected an array, got " + kind(v)}}.invalid()
	}
	var is issues
	for i, e := range a {
		checkImage(&is, "images["+strconv.Itoa(i)+"]", e)
	}
	if len(is) > 0 {
		return nil, is.invalid()
	}
	return a, nil
}

// requestAssets is the assets of a call (_request_assets): validated, or with drop the
// well-formed ones.
func requestAssets(v any, drop bool) (object, error) {
	o, isObject := v.(object)
	if drop {
		var out object
		for _, m := range o {
			var is issues
			checkAssetReference(&is, "", m.key)
			a := checkAsset(&is, "", m.val)
			if len(is) == 0 {
				out = append(out, member{m.key, a})
			}
		}
		return out, nil
	}
	if v == nil {
		return nil, nil
	}
	if !isObject {
		return nil, issues{{"assets", "expected an object of assets by reference, got " + kind(v)}}.invalid()
	}
	var is issues
	var out object
	for _, m := range o {
		loc := joinLoc("assets", m.key)
		checkAssetReference(&is, loc, m.key)
		out = append(out, member{m.key, checkAsset(&is, loc, m.val)})
	}
	if len(is) > 0 {
		return nil, is.invalid()
	}
	return out, nil
}

// Headers are the headers the call sends upstream, before RequestHeaders adds the key and the
// content type: the extra headers and, for a typesafe deployment, the client's danger-zone ones.
func (r *Request) Headers() []Header { return r.headers }

// Prepare checks the parameters the deployment does not take (_unsupported_params) and makes the
// call. TypeSafe never takes images (it takes them only in the OpenAI Decisions format), takes
// assets and box questions only with typesafe-danger-zone-images: true (box questions also only
// on a model that supports them), audio and videos only where its model or deployment says so,
// and no safety_identifier; LocalJev takes none of them. Without DropParams any of them fails the
// call with an UnsupportedParamsError (400) naming them; with it they are dropped, and a call
// left with no question fails (400).
func (r *Request) Prepare() (*Call, error) {
	d := r.opts.Deployment
	var names []string
	if r.safetyIdentifier != nil {
		names = append(names, "safety_identifier")
	}
	if len(r.images) > 0 {
		names = append(names, "images")
	}
	if len(r.assets) > 0 && !r.support.assets {
		names = append(names, "assets")
	}
	hasBox := false
	for _, q := range r.questions {
		hasBox = hasBox || q.typ == "box"
	}
	if hasBox && !r.support.boxQuestions {
		names = append(names, "box questions")
	}
	if len(r.audio) > 0 && !r.support.audio {
		names = append(names, "audio")
	}
	if len(r.videos) > 0 && !r.support.videos {
		names = append(names, "videos")
	}
	c := &Call{req: r, provider: d.Provider, model: d.UpstreamModel, sent: r.questions,
		assets: r.assets, audio: r.audio, videos: r.videos}
	if len(names) == 0 {
		return c, nil
	}
	if !r.opts.DropParams {
		return nil, unsupportedParams(d.Provider, d.Model, names)
	}
	if !r.support.assets {
		c.assets = nil
	}
	if !r.support.boxQuestions {
		c.sent = nil
		for _, q := range r.questions {
			if q.typ != "box" {
				c.sent = append(c.sent, q)
			}
		}
	}
	if len(c.sent) == 0 {
		return nil, nothingLeft(d.Provider, d.Model, names)
	}
	return c, nil
}

// Call is a System One call ready to send.
type Call struct {
	req      *Request
	provider string
	model    string
	// sent are the questions sent upstream: the client's, less those Prepare dropped, which the
	// response does not answer
	sent   []question
	assets object
	audio  []any
	videos []any
}

// Headers are the headers the call sends upstream, as Request.Headers.
func (c *Call) Headers() []Header { return c.req.headers }

// Path is where TypeSafe's System One API is on its base.
const Path = "/v1/systemone"

// Base is the base of a TypeSafe deployment's api_base, which may end with /v1
// (TypeSafeDecisionsConfig.get_complete_url): TypeSafe's own when it is empty.
func Base(apiBase string) string {
	return strings.TrimSuffix(cmp.Or(strings.TrimRight(apiBase, "/"), "https://api.typesafe.ai"), "/v1")
}

// UpstreamBody is the body LiteLLM sends the provider (ir_to_systemone_request), as httpx writes
// it: model, state, audio and videos (when there are), the questions (each with its type,
// instructions and criteria first, then its other members), and the assets (when there are). The
// body's other members are not sent. A number too large for a float (1e999) is the infinity Python
// reads it as, which httpx refuses to send: LiteLLM takes that for an APIConnectionError (500).
func (c *Call) UpstreamBody() ([]byte, error) {
	o := object{{"model", c.model}, {"state", c.req.state}}
	if len(c.audio) > 0 {
		o = append(o, member{"audio", c.audio})
	}
	if len(c.videos) > 0 {
		o = append(o, member{"videos", c.videos})
	}
	questions := make(object, 0, len(c.sent))
	for _, q := range c.sent {
		questions = append(questions, member{q.name, q.upstream()})
	}
	o = append(o, member{"questions", questions})
	if len(c.assets) > 0 {
		o = append(o, member{"assets", c.assets})
	}
	if f, ok := infinite(o); ok {
		return nil, notSent(f)
	}
	return httpxJSON.encode(o), nil
}

// upstream is the question as the body sends it (_systemone_question).
func (q question) upstream() object {
	o := object{{"type", q.typ}}
	if q.instructions != nil {
		o = append(o, member{"instructions", q.instructions})
	}
	switch q.typ {
	case "noul":
		if q.criteria != nil {
			o = append(o, member{"criteria", q.criteria})
		}
	case "choice", "score":
		o = append(o, member{"criteria", q.criteria})
	}
	return append(o, q.extras...)
}

// State is the client's state as JSON, written as UpstreamBody writes it, save a number too large
// for a float, which UpstreamBody refuses: State writes 1e999, which JSON.parse reads as Infinity as
// it reads the client's own literal.
func (c *Call) State() json.RawMessage { return stateJSON.encode(c.req.state) }

// QuestionJSON is one question of a call.
type QuestionJSON struct {
	// Name is the question's name, the key of its answer.
	Name string
	// Type is noul, choice, score or box.
	Type string
	// Instructions and Criteria are the question's, nil when absent or null; a box question has no
	// criteria.
	Instructions, Criteria json.RawMessage
}

// Questions are the questions the call sends upstream, in the client's order (after Prepare
// dropped what the deployment does not take), written as State writes the state.
func (c *Call) Questions() []QuestionJSON {
	out := make([]QuestionJSON, len(c.sent))
	for i, q := range c.sent {
		out[i] = QuestionJSON{Name: q.name, Type: q.typ}
		if q.instructions != nil {
			out[i].Instructions = stateJSON.encode(q.instructions)
		}
		if q.criteria != nil {
			out[i].Criteria = stateJSON.encode(q.criteria)
		}
	}
	return out
}
