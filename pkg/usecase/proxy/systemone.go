package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// decisionsProviders are the providers LiteLLM's Decisions calls reach (get_provider_decisions_config),
// which its refusal of any other deployment lists.
const decisionsProviders = "openai, openrouter, gemini, azure, azure_ai, ollama, ollama_chat, perplexity, typesafe, " +
	"parallel_ai, nace, strands_decider, laya, bespoke, empiriolabs, eu_jev, cloudflare, fireworks_ai, databricks, " +
	"litellm_proxy, hosted_vllm, lm_studio, vercel_ai_gateway"

// deploymentOnlyFields are the request fields only a deployment may set, which LiteLLM's System One
// route drops from the client's body (and from its fallbacks).
var deploymentOnlyFields = []string{"model_info", "use_litellm_proxy"}

// systemOne is what a System One call (POST /v1/systemone, LiteLLM's asystemone) carries through
// the proxy: the client's body, the request prepared for the deployment last tried, and its answer.
type systemOne struct {
	body *decisions.Body
	// hop is the body the deployment last tried was prepared from: the client's, with what its
	// fallback overrides
	hop *decisions.Body
	// call is the request prepared for the deployment last tried
	call *decisions.Call
	// silent: the body was refused before routing, which LiteLLM's route does without a log
	silent bool
	// unprepared: the call failed while LiteLLM prepared it for the deployment (prepare_call), before
	// it named the deployment: it is logged with the model group alone. provider is the provider its
	// error names (none for a body asking for the Decisions API).
	unprepared bool
	provider   string
	// usage is the served answer's, nil without one
	usage *decisions.Usage
	// unwritable: LiteLLM's proxy fails to write the answer (decisions.Response.Unwritable)
	unwritable bool
}

// parseSystemOne reads a System One body, which parse decoded: the fields only a deployment sets
// are dropped, and it is checked as LiteLLM's route checks it before it routes the call. There is
// no stream: a stream asked for is answered with the response.
func (c *call) parseSystemOne() error {
	dropDeploymentFields(c.req.Body)
	b, err := decisions.ParseBody(c.in.Body)
	if err == nil {
		err = b.CheckBeforeRouting()
	}
	if err != nil {
		c.sys.silent = true
		return err
	}
	c.sys.body = b
	return nil
}

// systemOneSnapshot is body as JSON, to tell whether the pre-call hooks changed it.
func systemOneSnapshot(body map[string]any) []byte {
	b, _ := json.Marshal(body)
	return b
}

// syncSystemOne reads the body again when the pre-call hooks changed it (before is its snapshot
// before them), so the call is prepared from what they left, as LiteLLM's route calls the router
// with the data its hooks returned. A body read again has its members in Go's order (sorted).
func (c *call) syncSystemOne(before []byte) error {
	after, err := json.Marshal(c.req.Body)
	if err != nil {
		return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "InternalServerError",
			Detail: "the body a pre-call hook left cannot be written: " + err.Error()}
	}
	if bytes.Equal(before, after) {
		return nil
	}
	b, err := decisions.ParseBody(after)
	if err != nil {
		return err
	}
	c.sys.body = b
	return nil
}

// dropDeploymentFields drops the fields only a deployment sets from body and its fallbacks.
func dropDeploymentFields(body map[string]any) {
	for _, k := range deploymentOnlyFields {
		delete(body, k)
	}
	fallbacks, _ := body["fallbacks"].([]any)
	for _, f := range fallbacks {
		if m, ok := f.(map[string]any); ok {
			for _, k := range deploymentOnlyFields {
				delete(m, k)
			}
		}
	}
	if o, ok := body["router_settings_override"].(map[string]any); ok {
		dropDeploymentFields(o)
	}
}

// useSystemOne prepares the call for d as LiteLLM's prepare_call does: a body asking for the
// Decisions API is refused, then a deployment of a provider with no System One API, then what the
// provider cannot take (unless the call drops it). params, what a fallback hop overrides, are laid
// over the body first, as LiteLLM's router lays them over the call's parameters.
func (c *call) useSystemOne(d llm.Deployment, params map[string]any) error {
	c.sys.call, c.sys.unprepared = nil, false
	c.answeredModel, c.billStamped, c.upstreamCost = "", false, nil
	unprepared := func(provider llm.Provider, err error) error {
		c.sys.unprepared, c.sys.provider = true, string(provider)
		return err
	}
	if _, ok := c.req.Body["input"]; ok {
		return unprepared("", &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError",
			Detail: "Requests with 'input' go through litellm.decisions"})
	}
	if d.API(hook.CallTypeSystemOne) == "" {
		return unprepared(d.Provider, &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError",
			Detail: fmt.Sprintf("Unknown Decisions provider '%s'. Supported providers: %s", d.Provider, decisionsProviders)})
	}
	c.deployment = d
	body, err := c.sys.body.With(params)
	if err != nil {
		return unprepared(d.Provider, err)
	}
	c.sys.hop = body
	extra, err := c.systemOneExtraHeaders(d, params)
	if err != nil {
		return err
	}
	req, err := body.Validate(decisions.Options{
		Deployment: decisions.Deployment{
			Model:                string(d.Provider) + "/" + d.UpstreamModel,
			UpstreamModel:        d.UpstreamModel,
			Provider:             string(d.Provider),
			Mode:                 d.ModelInfo.Mode,
			SupportsBoxQuestions: d.ModelInfo.SupportsBoxQuestions,
			SupportsAudioInput:   d.ModelInfo.SupportsAudioInput,
			SupportsVideoInput:   d.ModelInfo.SupportsVideoInput,
		},
		ExtraHeaders:  extra,
		ClientHeaders: c.clientSystemOneHeaders(),
		DropParams:    c.dropsParamsWith(params),
	})
	if err != nil {
		return unprepared(d.Provider, err)
	}
	if d.Provider == llm.ProviderTypeSafe && d.APIKey == "" {
		return unprepared(d.Provider, &hook.HTTPError{StatusCode: http.StatusUnauthorized, Class: "AuthenticationError",
			Detail: fmt.Sprintf("Missing API key for Decisions provider '%s'", d.Provider)})
	}
	call, err := req.Prepare()
	if err != nil {
		return unprepared(d.Provider, err)
	}
	c.sys.call, c.endpoint = call, ""
	if d.Provider == llm.ProviderTypeSafe {
		// LiteLLM logs it even when the call never reaches it
		c.endpoint = decisions.Base(d.APIBase) + decisions.Path
	}
	return nil
}

// systemOneExtraHeaders is the extra_headers the call carries: the fallback hop's (params) or the
// body's when it has the member, whatever its value, else the deployment's, as LiteLLM's router
// lays the call's parameters over the deployment's.
func (c *call) systemOneExtraHeaders(d llm.Deployment, params map[string]any) (any, error) {
	if v, ok := params["extra_headers"]; ok {
		return v, nil
	}
	if v, ok := c.req.Body["extra_headers"]; ok {
		return v, nil
	}
	if len(d.ExtraHeaders) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(d.ExtraHeaders)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// systemOneHeaders are the headers a System One call is sent with: its extra headers and the
// client's danger-zone ones (the gateway adds the deployment's credential and the content type,
// as RequestHeaders does). Two whose names differ in case alone are sent as one, their values
// joined with ", " in their order, as httpx sends the two keys of LiteLLM's dict.
func (c *call) systemOneHeaders() http.Header {
	h := http.Header{}
	for _, x := range c.sys.call.Headers() {
		name := http.CanonicalHeaderKey(x.Name)
		if v, ok := h[name]; ok {
			h[name] = []string{v[0] + ", " + x.Value}
			continue
		}
		h[name] = []string{x.Value}
	}
	return h
}

// readSystemOne reads the provider's answer to the call, normalized as LiteLLM answers the client:
// an answer it cannot read fails the attempt, for the router to retry.
func (c *call) readSystemOne(ctx context.Context, resp *llm.UpstreamResponse) (*llm.UpstreamResponse, error) {
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	c.endpoint = resp.URL
	if err != nil {
		return nil, unreachable(ctx, c.deployment.Provider, err)
	}
	parsed, err := c.sys.call.ParseResponse(raw)
	if err != nil {
		return nil, c.systemOneFailure(err)
	}
	c.sys.usage, c.sys.unwritable = parsed.Usage, parsed.Unwritable
	// the client gets the answer LiteLLM gives (ORJSONResponse), none of the provider's headers
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(parsed.Body)),
		URL:        resp.URL,
	}, nil
}

// systemOneFailure is err, of the decisions package, as the failure of the deployment's provider.
func (c *call) systemOneFailure(err error) error {
	status, message, _, _ := hook.Describe(err)
	class := ""
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		class = he.Class
	}
	return &hook.ServiceError{Service: string(c.deployment.Provider), StatusCode: status, Class: class, Message: message, Type: exceptionType(status)}
}

// systemOnePriced is resp, the client's answer, with the usage LiteLLM prices it by (_decisions_usage):
// the prompt's cached tokens beside the others. It is false when LiteLLM cannot price them.
func (c *call) systemOnePriced(resp map[string]any) (map[string]any, bool) {
	usage, ok := resp["usage"].(map[string]any)
	if !ok || c.sys.usage == nil {
		return resp, true
	}
	usage = maps.Clone(usage)
	// LiteLLM takes a negative count from the input too, which adds to its tokens
	input := c.sys.usage.InputTokens
	for _, n := range []int64{c.sys.usage.CachedTokens, c.sys.usage.CacheWriteTokens} {
		if n < 0 {
			input = cappedSub(input, n)
		}
	}
	usage["input_tokens"] = input
	usage["input_tokens_details"] = map[string]any{
		"cached_tokens": c.sys.usage.CachedTokens, "cache_write_tokens": c.sys.usage.CacheWriteTokens,
	}
	resp = maps.Clone(resp)
	resp["usage"] = usage
	return resp, !c.sys.usage.Unpriced
}

// cappedSub is a - b of a negative b, at most the largest int64.
func cappedSub(a, b int64) int64 {
	if a > math.MaxInt64+b {
		return math.MaxInt64
	}
	return a - b
}

// unhandled answers as LiteLLM's proxy does when it fails with an exception of no kind it knows
// (_unhandled_exception_response), without its own headers.
func (c *call) unhandled(w Sink) {
	h := w.Header()
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-litellm-") {
			h.Del(k)
		}
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, `{"error":{"message":"Internal server error","type":"internal_server_error"}}`)
}

// systemOneLog makes p the log of a System One call as LiteLLM writes it: the call's fields as its
// one message, no model parameters, and a call that failed before it was prepared for a deployment
// with its model group alone.
func (c *call) systemOneLog(p *callback.StandardLoggingPayload) {
	p.ModelParameters = map[string]any{}
	switch {
	case c.unreadable:
		// the route could not read the body: the log has none of it
		p.Metadata.RequesterMetadata = nil
	case c.refused:
		// refused for its key, before the route reads the body
		p.Messages = []any{map[string]any{"content": "default-message-value", "role": "user"}}
		p.Metadata.RequesterMetadata = nil
	case c.unknownModel:
		// refused by the router, before asystemone logs what the call asks
		p.Messages = []any{map[string]any{"content": "default-message-value", "role": "user"}}
	case c.sys.hop != nil:
		// what the hop that served the call (or failed it last) was asked, as LiteLLM logs the call's
		// parameters with its fallback's laid over them
		p.Messages = []any{map[string]any{"role": "user", "content": c.sys.hop.LogContent()}}
	case c.sys.body != nil:
		p.Messages = []any{map[string]any{"role": "user", "content": c.sys.body.LogContent()}}
	}
	if p.Status == callback.StatusSuccess && (c.sys.usage == nil || c.sys.usage.Unpriced) {
		// LiteLLM does not price an answer without usage, nor count it
		p.CostBreakdown = nil
		if c.sys.usage == nil {
			p.Metadata.UsageObject = map[string]any{}
		}
	}
	if !c.sys.unprepared || p.Status != callback.StatusFailure {
		return
	}
	p.Model, p.ModelID, p.ModelGroup, p.APIBase = c.req.Model, "", "", ""
	p.CustomLLMProvider = callback.OptionalString("")
	p.HiddenParams.ModelID, p.HiddenParams.APIBase = "", callback.OptionalString("")
	p.HiddenParams.LiteLLMModelName = callback.OptionalString("")
	if p.ErrorInformation != nil {
		p.ErrorInformation.LLMProvider = new(c.sys.provider)
	}
}

// exceptionType is the type of the exception LiteLLM maps a provider's status to, as its proxy
// answers it.
func exceptionType(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusTooManyRequests:
		return "throttling_error"
	case status >= http.StatusInternalServerError:
		return "internal_server_error"
	}
	return "invalid_request_error"
}

// clientSystemOneHeaders are the client headers a System One call may forward (its danger-zone
// headers): none for an auto router's classifier call, which LiteLLM makes with the deployment's
// own headers alone, whatever the client sent.
func (c *call) clientSystemOneHeaders() http.Header {
	if c.classifies != nil {
		return nil
	}
	return c.in.Header
}
