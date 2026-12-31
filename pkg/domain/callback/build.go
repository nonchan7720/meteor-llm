package callback

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// PayloadInput is what a StandardLoggingPayload is built from.
type PayloadInput struct {
	Request *hook.Request
	// Sent, if set, is the request as it was translated or mapped for the provider: LiteLLM logs its
	// messages, system prompt and parameters in place of Request's. Without messages and input, it is
	// logged with Request's, which LiteLLM was called with, and with the system prompt of Request's that it
	// passes on among its parameters.
	Sent map[string]any
	// Translated says the provider was sent the call in another API than the client's: LiteLLM logs the
	// parameters of the call it made, without the defaults of the client's API.
	Translated bool
	// Response is the response (assembled, for a stream), if there is one.
	Response map[string]any
	// Err is the error the call failed with; nil on success.
	Err error

	StartTime           time.Time
	EndTime             time.Time
	CompletionStartTime time.Time

	// Provider is the deployment's provider (custom_llm_provider), APIBase where it was sent, and
	// UpstreamModel the model name sent upstream.
	Provider      string
	APIBase       string
	UpstreamModel string
	// ModelID identifies the deployment.
	ModelID     string
	RequesterIP string
	// NoModel says the call names no model the proxy knows: LiteLLM's log of it names no model group
	// and has no model parameters, as no deployment was asked.
	NoModel bool
	// Unreadable says the request's body is no JSON object: LiteLLM logs the call with its default
	// message and none of the requester's details, which it had not read yet.
	Unreadable bool
	// Counted is the usage of a stream cut short, which has no response to read it from: what the
	// proxy counted of it. It is logged in place of the response's.
	Counted *CountedUsage
	// ReportedTotal, if not 0, is the total of tokens the provider reported for a response translated
	// into the client's API, which carries none: LiteLLM logs the usage of the call it made.
	ReportedTotal int
	// ChatUsage, if set, is the usage of the Chat Completions response the Response was translated from:
	// LiteLLM logs it, with the details its provider gave alone.
	ChatUsage map[string]any
}

// CountedUsage is the usage the proxy counted of a stream cut short.
type CountedUsage struct {
	// Prompt is the prompt's tokens, of which CacheRead were read from the cache and CacheWrite
	// written to it; Completion the tokens the stream generated.
	Prompt, CacheRead, CacheWrite, Completion int
	// Details is where the counts come from, which says the token details LiteLLM logs with them.
	Details UsageDetails
}

// UsageDetails is where the usage of a stream cut short comes from, as LiteLLM tells by the token
// details it logs.
type UsageDetails int

const (
	// NoDetails: LiteLLM's estimate of a Responses stream, without details.
	NoDetails UsageDetails = iota
	// ReadDetails: the prompt's tokens are the provider's (from the start of its stream), with the
	// details LiteLLM reads from a stream's chunks.
	ReadDetails
	// ChatDetails: LiteLLM's estimate of a chat stream (its chunks and the prompt of its messages),
	// with a chat usage's details, which have no text count for the prompt.
	ChatDetails
)

// usageObject is the usage_object of u.
func (u *CountedUsage) usageObject() map[string]any {
	total := u.Prompt + u.Completion
	out := map[string]any{
		"prompt_tokens": u.Prompt, "completion_tokens": u.Completion, "total_tokens": total,
		"prompt_tokens_details": nil, "completion_tokens_details": nil,
	}
	switch u.Details {
	case ReadDetails:
		out["prompt_tokens_details"] = map[string]any{
			"audio_tokens": nil, "cache_creation_tokens": u.CacheWrite, "cache_write_tokens": u.CacheWrite,
			"cached_tokens": u.CacheRead, "image_tokens": nil, "initial_prompt_tokens": nil,
			"text_tokens": u.Prompt - u.CacheRead - u.CacheWrite, "video_tokens": nil,
		}
	case ChatDetails:
		out["prompt_tokens_details"] = map[string]any{
			"audio_tokens": nil, "cached_tokens": u.CacheRead, "image_tokens": nil,
			"initial_prompt_tokens": nil, "text_tokens": nil, "video_tokens": nil,
		}
	default:
		return out
	}
	out["completion_tokens_details"] = map[string]any{
		"accepted_prediction_tokens": nil, "audio_tokens": nil, "image_tokens": nil,
		"reasoning_tokens": 0, "rejected_prediction_tokens": nil, "text_tokens": u.Completion, "video_tokens": nil,
	}
	return out
}

// loggedParam is whether the request field k, set to v, is logged in model_parameters: LiteLLM logs
// a call's optional_params, which hold no null and not the model, less those that are no parameter of
// any API (loggedParams). LiteLLM's own keyword arguments (fastest_response, num_retries, ...) and the
// provider-specific fields it passes on are not logged.
func loggedParam(k string, v any) bool {
	return v != nil && k != "model" && loggedParams[k]
}

// entryCredentials are the fields LiteLLM logs as REDACTED in an entry of tools or mcp_servers, null or not
// (_without_entry_credentials).
var entryCredentials = map[string]bool{"authorization": true, "authorization_token": true, "headers": true}

// credentialName is a name of another field that carries a credential, at any depth of a parameter. LiteLLM
// logs these, and entryCredentials deeper down, as they are; this proxy does not, as it never logs a credential.
var credentialName = regexp.MustCompile(`(?i)authorization|cookie|passw(or)?d|secret|credential|(^|[-_])token$|(^|[-_])api[-_]?key$|[-_]key$`)

// schemaNames are the fields of a JSON schema whose fields are schemas by a name the user chose: a property may
// well be called token. The schema's other fields are read as any, as a translation may put a tool's there.
var schemaNames = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}

// LoggedValue is the value v of a request's parameter as model_parameters has it: without the credentials its
// fields and URLs carry, those of an MCP server above all. v is not changed.
func LoggedValue(v any) any {
	if _, ok := v.(string); ok {
		return v
	}
	return withoutCredentials(v, false)
}

// withoutCredentials is LoggedValue of v; named is whether v is the value of one of schemaNames.
func withoutCredentials(v any, named bool) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = withoutCredentials(e, false)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, value := range v {
			schema, isObject := value.(map[string]any)
			switch {
			case named && isObject:
				value = withoutCredentials(schema, false)
			case entryCredentials[name] || value != nil && credentialName.MatchString(name):
				value = "REDACTED"
			default:
				value = withoutCredentials(value, schemaNames[name])
			}
			out[name] = value
		}
		return out
	case string:
		if strings.Contains(v, "://") && !strings.ContainsAny(v, " \n") {
			return redactedURL(v)
		}
	}
	return v
}

// withLoggedTools is m, an input item or a response that may list tools, with those as they are logged.
func withLoggedTools(m map[string]any) map[string]any {
	tools, ok := m["tools"].([]any)
	if !ok {
		return m
	}
	m = maps.Clone(m)
	m["tools"] = LoggedValue(tools)
	return m
}

// masterKeyHash stands for the master key in the logs, as LiteLLM writes it: not even its hash is
// logged.
const masterKeyHash = "litellm_proxy_master_key"

// NewPayload builds the StandardLoggingPayload of a call (LiteLLM's get_standard_logging_object_payload).
func NewPayload(in PayloadInput) *StandardLoggingPayload {
	req := in.Request
	if req == nil {
		req = &hook.Request{}
	}
	// the exception names the deployment's provider, even where the log names none
	refused, provider := hook.RefusalOf(in.Err), in.Provider
	if refused == hook.RefusedUnsent || refused >= hook.RefusedBeforeParams {
		in.APIBase = ""
	}
	in.APIBase = redactedURL(in.APIBase)
	logged := req.Body
	if in.Sent != nil {
		logged = in.Sent
	}
	userAgent, requesterIP := req.Headers.Get("User-Agent"), in.RequesterIP
	if in.Unreadable {
		userAgent, requesterIP = "", ""
	}
	model := in.UpstreamModel
	if model == "" {
		model = req.Model
	}
	if in.Provider != "" && !strings.HasPrefix(model, in.Provider+"/") {
		model = in.Provider + "/" + model
	}
	keyHash := req.Auth.APIKeyHash
	if req.Auth.UserRole == hook.RoleProxyAdmin {
		keyHash = masterKeyHash
	}
	// the metadata the client sent with the request (Anthropic's user_id, the Responses API's
	// key-value pairs)
	requesterMetadata, _ := req.Body["metadata"].(map[string]any)
	// the end user LiteLLM reads from the body (get_end_user_id_from_request_body): user, then
	// metadata.user_id, then safety_identifier
	endUser := cmp.Or(req.Auth.EndUserID, str(req.Body["user"]), str(requesterMetadata["user_id"]), str(req.Body["safety_identifier"]))
	if req.CallType == hook.CallTypeCompletion || req.CallType == hook.CallTypeSystemOne {
		requesterMetadata = chatRequesterMetadata(req, requesterMetadata)
	}
	p := &StandardLoggingPayload{
		ID:                 req.CallID,
		TraceID:            cmp.Or(req.TraceID, req.CallID),
		LiteLLMCallID:      OptionalString(req.CallID),
		CallType:           string(req.CallType),
		Stream:             OptionalBool(req.Stream),
		Status:             StatusSuccess,
		CustomLLMProvider:  OptionalString(in.Provider),
		StartTime:          seconds(in.StartTime),
		EndTime:            seconds(in.EndTime),
		Model:              model,
		ModelGroup:         req.Model,
		ModelID:            in.ModelID,
		APIBase:            in.APIBase,
		RequestTags:        requestTags(req, userAgent),
		EndUser:            OptionalString(endUser),
		RequesterIPAddress: OptionalString(requesterIP),
		UserAgent:          OptionalString(userAgent),
		Messages:           messages(req.CallType, promptOf(in, req)),
		ModelParameters:    map[string]any{},
		GuardrailInfo:      req.GuardrailInformation,
		ErrorInformation:   &ErrorInformation{LLMProvider: new("")},
		Metadata: Metadata{
			KeyHash:                OptionalString(keyHash),
			KeyAlias:               OptionalString(req.Auth.KeyAlias),
			KeyUserID:              OptionalString(req.Auth.UserID),
			KeyTeamID:              OptionalString(req.Auth.TeamID),
			KeyEndUserID:           OptionalString(endUser),
			KeyRequestRoute:        req.Route,
			RequesterIPAddress:     OptionalString(requesterIP),
			UserAgent:              OptionalString(userAgent),
			RequesterMetadata:      requesterMetadata,
			RequesterCustomHeaders: customHeaders(req.Headers),
			AppliedGuardrails:      append([]string{}, req.AppliedGuardrails...),
			RoutingDecision:        req.RoutingDecision,
		},
		HiddenParams: HiddenParams{ModelID: in.ModelID, APIBase: OptionalString(in.APIBase), LiteLLMOverheadTimeMs: new(float64)},
	}
	if in.Provider != "" {
		// a call no deployment was picked for has no model of LiteLLM's
		p.HiddenParams.LiteLLMModelName = OptionalString(model)
	}
	if refused == hook.RefusedBeforeProvider {
		// the model is named with its provider all the same
		p.CustomLLMProvider = ""
	}
	if !in.StartTime.IsZero() && !in.EndTime.IsZero() {
		p.ResponseTime = in.EndTime.Sub(in.StartTime).Seconds()
	}
	p.CompletionStartTime = p.EndTime
	if !in.CompletionStartTime.IsZero() {
		p.CompletionStartTime = seconds(in.CompletionStartTime)
	}
	switch {
	case in.NoModel:
		p.ModelGroup = ""
	case refused == hook.RefusedByHook:
		if stream, ok := req.Body["stream"]; ok {
			p.ModelParameters["stream"] = stream
		}
	case refused >= hook.RefusedBeforeParams:
	case in.Unreadable:
		p.Messages = []any{map[string]any{"content": "default-message-value", "role": "user"}}
		p.Metadata.RequesterCustomHeaders = nil
	default:
		for k, v := range logged {
			if loggedParam(k, v) {
				p.ModelParameters[k] = LoggedValue(v)
			}
		}
		if _, ok := p.ModelParameters["stream"]; !ok && refused <= hook.RefusedUnsent && !in.Translated &&
			(req.CallType == hook.CallTypeAnthropicMessages || req.CallType == hook.CallTypeCompletion) {
			p.ModelParameters["stream"] = false
		}
		if req.CallType == hook.CallTypeCompletion && req.Stream {
			// the proxy asks a Chat Completions stream for its usage (stream_usage_tracking_updates)
			p.ModelParameters["stream_options"] = ChatStreamOptions(req.Body["stream_options"])
		}
	}
	if req.Stream || in.Err != nil {
		// LiteLLM leaves it unset on a successful call that was not streamed (see also call.payload)
		p.CacheHit = new(false)
	}
	p.StatusFields = StatusFields{LLMAPIStatus: StatusSuccess, GuardrailStatus: AggregateGuardrailStatus(req.GuardrailInformation)}

	if in.Response != nil {
		p.Response = withLoggedTools(in.Response) // the Responses API's names the request's tools
		if req.CallType == hook.CallTypeCompletion {
			p.Response = chatLoggedResponse(in.Response)
		}
		if req.CallType == hook.CallTypeGetResponses && req.Stream {
			// a stored response read as a stream is logged without the usage it had
			p.Metadata.UsageObject = map[string]any{}
		} else if usage, ok := in.Response["usage"].(map[string]any); ok {
			u := usageObject(req.CallType, usage)
			if in.ChatUsage != nil {
				u = apiformat.ChatUsage(in.ChatUsage)
			}
			p.PromptTokens = intOf(u["prompt_tokens"])
			p.CompletionTokens = intOf(u["completion_tokens"])
			if in.ReportedTotal != 0 {
				u["total_tokens"] = in.ReportedTotal
			}
			p.TotalTokens = intOf(u["total_tokens"])
			p.Metadata.UsageObject = u
		}
	}
	if in.Counted != nil {
		u := in.Counted
		p.PromptTokens, p.CompletionTokens, p.TotalTokens = u.Prompt, u.Completion, u.Prompt+u.Completion
		p.Metadata.UsageObject = u.usageObject()
	}
	if in.Err != nil {
		p.Status = StatusFailure
		p.StatusFields.LLMAPIStatus = StatusFailure
		// LiteLLM's failure log has no response, whatever a stream gave before it failed (its usage
		// counts, above)
		p.Response = map[string]any{}
		if p.Metadata.UsageObject == nil {
			p.Metadata.UsageObject = map[string]any{}
		}
		p.HiddenParams.LiteLLMOverheadTimeMs = nil
		status, class, message := errorCode(in.Err)
		errStr := in.Err.Error()
		p.ErrorStr = &errStr
		errClass := cmp.Or(class, errorClass(status, message))
		code := providerErrorCode(in.Err)
		if codeless[errClass] {
			code = ""
		}
		p.ErrorInformation = &ErrorInformation{
			ErrorCode:       cmp.Or(code, strconv.Itoa(status)),
			ErrorClass:      errClass,
			LLMProvider:     new(provider),
			ErrorMessage:    message,
			NormalizedError: OptionalString(NormalizedError(status, class, message)),
		}
		if errClass == "ReadError" || errClass == "ReadTimeout" {
			// httpx's, reading a provider's stream: LiteLLM does not map it to a provider's failure
			p.ErrorInformation.ErrorCode, p.ErrorInformation.LLMProvider = "", new("")
		}
		switch {
		case errClass == "BedrockError" || errClass == "HTTPException" || hook.ProxyClass(errClass):
			// raised by Bedrock's stream (or the proxy) and not mapped: it names no provider
			p.ErrorInformation.LLMProvider = new("")
		case errClass == "UnsupportedParamsError":
			if he, ok := errors.AsType[*hook.HTTPError](in.Err); !ok || !he.NamesProvider {
				p.ErrorInformation.LLMProvider = nil
			}
		default:
			if he, ok := errors.AsType[*hook.HTTPError](in.Err); ok && he.NoProvider {
				p.ErrorInformation.LLMProvider = new("")
			}
		}
		if pe, ok := errors.AsType[*hook.ProxyError](in.Err); ok {
			// the proxy refused the call itself: no provider was involved
			p.ErrorInformation.ErrorClass = cmp.Or(pe.Class, "ProxyException")
			p.ErrorInformation.LLMProvider = new("")
		}
	}
	return p
}

// usageObject is the usage in the chat completions shape LiteLLM logs, whichever API the call used:
// prompt_tokens (with the cache, on the Messages API), completion_tokens, total_tokens and their
// details.
func usageObject(ct hook.CallType, usage map[string]any) map[string]any {
	if ct == hook.CallTypeCompletion {
		return apiformat.ChatUsage(usage)
	}
	input, output := intOf(usage["input_tokens"]), intOf(usage["output_tokens"])
	if ct == hook.CallTypeSystemOne {
		// _decisions_usage: the tokens alone
		return map[string]any{
			"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output,
			"prompt_tokens_details": nil, "completion_tokens_details": nil,
		}
	}
	if ct == hook.CallTypeResponses {
		in, _ := usage["input_tokens_details"].(map[string]any)
		out, _ := usage["output_tokens_details"].(map[string]any)
		total := intOf(usage["total_tokens"])
		if total == 0 {
			total = input + output
		}
		return map[string]any{
			"prompt_tokens":     input,
			"completion_tokens": output,
			"total_tokens":      total,
			"prompt_tokens_details": map[string]any{
				"audio_tokens": nil, "cached_tokens": intOf(in["cached_tokens"]), "image_tokens": nil,
				"initial_prompt_tokens": nil, "text_tokens": nil, "video_tokens": nil,
			},
			"completion_tokens_details": map[string]any{
				"accepted_prediction_tokens": nil, "audio_tokens": nil, "image_tokens": nil,
				"reasoning_tokens": intOf(out["reasoning_tokens"]), "rejected_prediction_tokens": nil,
				"text_tokens": nil, "video_tokens": nil,
			},
		}
	}
	cacheRead, cacheWrite := intOf(usage["cache_read_input_tokens"]), intOf(usage["cache_creation_input_tokens"])
	prompt := input + cacheRead + cacheWrite
	return map[string]any{
		"prompt_tokens":               prompt,
		"completion_tokens":           output,
		"total_tokens":                prompt + output,
		"cache_read_input_tokens":     cacheRead,
		"cache_creation_input_tokens": cacheWrite,
		"service_tier":                usage["service_tier"],
		"inference_geo":               usage["inference_geo"],
		"iterations":                  nil,
		"speed":                       nil,
		"prompt_tokens_details": map[string]any{
			"audio_tokens": nil, "cache_creation_tokens": cacheWrite, "cache_write_tokens": cacheWrite,
			"cached_tokens": cacheRead, "image_tokens": nil, "initial_prompt_tokens": nil,
			"text_tokens": input, "video_tokens": nil,
		},
		"completion_tokens_details": map[string]any{
			"accepted_prediction_tokens": nil, "audio_tokens": nil, "image_tokens": nil,
			"reasoning_tokens": 0, "rejected_prediction_tokens": nil, "text_tokens": output, "video_tokens": nil,
		},
	}
}

// urlUserinfo is the credentials of a URL, up to its host, and urlSecret a query parameter that carries one.
var (
	urlUserinfo = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://)[^/?#]*@`)
	urlSecret   = regexp.MustCompile(`(?i)([?&][^=&#]*(?:key|token|secret|password|signature|sig|credential|auth|code)[^=&#]*=)[^&#]*`)
)

// redactedURL is u without the credentials it carries: an api_base may hold some, and the logs never do.
// LiteLLM masks a key= parameter alone, but for its last four characters (mask_api_base_credentials).
func redactedURL(u string) string {
	return urlSecret.ReplaceAllString(urlUserinfo.ReplaceAllString(u, "${1}REDACTED@"), "${1}REDACTED")
}

func seconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixNano()) / float64(time.Second)
}

// requestTags are the tags the client set (the request's tags, then its metadata's), then the
// User-Agent's (LiteLLM's _get_user_agent_tags): its product, and the whole value.
func requestTags(req *hook.Request, userAgent string) []string {
	out := tags(req.Body)
	for _, t := range tags(req.Metadata) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if userAgent != "" {
		if product, _, ok := strings.Cut(userAgent, "/"); ok {
			out = append(out, "User-Agent: "+product)
		}
		out = append(out, "User-Agent: "+userAgent)
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// tags are the tags of m, an object with a "tags" list.
func tags(m map[string]any) []string {
	out := []string{}
	switch v := m["tags"].(type) {
	case []string:
		out = append(out, v...)
	case []any:
		for _, t := range v {
			if s, ok := t.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// promptOf is the request whose conversation the call of in, made for req, is logged with (see
// PayloadInput.Sent). It has no system prompt but the one LiteLLM logs: a Messages call's own, and one another
// API's call passes on to a provider that is not called through the OpenAI SDK, which gets it in extra_body.
func promptOf(in PayloadInput, req *hook.Request) map[string]any {
	if in.Sent["messages"] != nil || in.Sent["input"] != nil {
		return in.Sent
	}
	passedOn := in.Sent["system"] != nil
	switch {
	case in.Sent != nil:
	case req.CallType == hook.CallTypeAnthropicMessages:
		passedOn = true
	case req.CallType == hook.CallTypeCompletion:
		passedOn = in.Provider == string(llm.ProviderBedrock) && hook.RefusalOf(in.Err) < hook.RefusedBeforeProvider
	}
	if passedOn || req.Body["system"] == nil {
		return req.Body
	}
	prompt := maps.Clone(req.Body)
	delete(prompt, "system")
	return prompt
}

// messages is the conversation of the request (body) as LiteLLM logs it: Anthropic's messages or the
// Responses API's input (a string input is one user message, and an empty input LiteLLM's placeholder), after
// the system prompt (append_system_prompt_messages).
func messages(ct hook.CallType, body map[string]any) any {
	switch ct {
	case hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems:
		return []any{}
	}
	conversation := conversationOf(body)
	list, isList := conversation.([]any)
	system := body["system"]
	switch v := system.(type) {
	case string:
	case []any:
		isList = isList && len(v) > 0
	default:
		return conversation
	}
	if !isList {
		return conversation
	}
	if len(list) > 0 {
		if first, _ := list[0].(map[string]any); first["role"] == "system" && reflect.DeepEqual(first["content"], system) {
			return conversation
		}
	}
	return append([]any{map[string]any{"role": "system", "content": system}}, list...)
}

func conversationOf(body map[string]any) any {
	if m, ok := body["messages"]; ok {
		return m
	}
	if s, ok := body["input"].(string); ok {
		return []any{map[string]any{"role": "user", "content": cmp.Or(s, "default-message-value")}}
	}
	items, ok := body["input"].([]any)
	if !ok {
		return body["input"]
	}
	if len(items) == 0 {
		return []any{map[string]any{"role": "user", "content": "default-message-value"}}
	}
	out := make([]any, len(items))
	for i, item := range items {
		if m, ok := item.(map[string]any); ok {
			item = withLoggedTools(m) // a tool search's output lists the tools it found
		}
		out[i] = item
	}
	return out
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// errorCode is the status, the LiteLLM exception class (if the error names one) and the message of err.
func errorCode(err error) (status int, class, message string) {
	if e, ok := errors.AsType[*hook.HTTPError](err); ok {
		msg, _ := e.MessageAndFields()
		return e.StatusCode, e.Class, msg
	}
	if e, ok := errors.AsType[*hook.ServiceError](err); ok {
		return e.StatusCode, e.Class, e.Message
	}
	if e, ok := errors.AsType[*hook.ProxyError](err); ok {
		return e.StatusCode, e.Class, e.Message
	}
	if e, ok := errors.AsType[*hook.GuardrailRaisedError](err); ok {
		return cmp.Or(e.StatusCode, http.StatusBadRequest), "", e.Message
	}
	return http.StatusInternalServerError, "", err.Error()
}

// codeless are the exceptions LiteLLM raises anew for a provider's failure, without the provider's
// error code: their error_code is the status.
var codeless = map[string]bool{"RateLimitError": true, "ContextWindowExceededError": true}

// errorClass is the name of the exception LiteLLM raises for a failure with this status.
func errorClass(status int, message string) string {
	if strings.HasPrefix(message, "Connection error") {
		return "APIConnectionError"
	}
	return llm.StatusClass(status)
}

// The stable failure codes of LiteLLM's error_normalization, by what the message says, then by status.
var (
	normalizedByMessage = []struct {
		pattern *regexp.Regexp
		code    string
	}{
		{regexp.MustCompile(`(?i)upstream passthrough request failed`), "500_UPSTREAM_PASSTHROUGH"},
		{regexp.MustCompile(`(?i)budget has been exceeded|max budget|crossed budget`), "429_BUDGET_EXCEEDED"},
		{regexp.MustCompile(`(?i)no healthy deployments?|no deployments available`), "429_NO_HEALTHY_DEPLOYMENTS"},
		{regexp.MustCompile(`(?i)not allowed to access model due to tags configuration`), "403_MODEL_ACCESS_DENIED"},
		{regexp.MustCompile(`(?i)is not supported for provider|not implemented`), "500_UNSUPPORTED_OPERATION"},
		{regexp.MustCompile(`(?i)context window|context length|(prompt|input) is too long|tokens? ?> ?\d+ ?maximum`), "400_CONTEXT_WINDOW_EXCEEDED"},
		{regexp.MustCompile(`(?i)missing required parameter|field required`), "400_MISSING_REQUIRED_PARAMETER"},
		{regexp.MustCompile(`(?i)overloaded|unable to process your request`), "503_PROVIDER_OVERLOADED"},
		{regexp.MustCompile(`(?i)connection error|APIConnectionError|TransferEncodingError|payload is not completed|connection reset` +
			`|peer closed connection|incomplete chunked read`), "500_PROVIDER_CONNECTION_ERROR"},
		{regexp.MustCompile(`(?i)timed? ?out`), "408_UPSTREAM_TIMEOUT"},
	}
	normalizedByStatus = map[int]string{
		400: "400_INVALID_REQUEST", 401: "401_AUTHENTICATION_FAILED", 403: "403_PERMISSION_DENIED",
		404: "404_RESOURCE_NOT_FOUND", 408: "408_UPSTREAM_TIMEOUT", 422: "400_INVALID_PARAMETER_VALUE",
		429: "429_RATE_LIMIT_EXCEEDED", 500: "500_PROVIDER_INTERNAL_ERROR", 502: "500_PROVIDER_INTERNAL_ERROR",
		503: "503_PROVIDER_OVERLOADED", 504: "408_UPSTREAM_TIMEOUT", 529: "503_PROVIDER_OVERLOADED",
	}
)

// normalizedByClass are the stable codes of the LiteLLM exception classes whose messages are the
// proxy's own wording, not LiteLLM's: they go by the class alone.
var normalizedByClass = map[string]string{
	"APIConnectionError":         "500_PROVIDER_CONNECTION_ERROR",
	"ReadError":                  "500_PROVIDER_CONNECTION_ERROR",
	"MidStreamFallbackError":     "500_ROUTER_FALLBACK_FAILURE",
	"ContextWindowExceededError": "400_CONTEXT_WINDOW_EXCEEDED",
	"Timeout":                    "408_UPSTREAM_TIMEOUT",
}

// classTable is LiteLLM's table of classes, for the others: what their message says comes first.
var classTable = map[string]string{
	"AuthenticationError":         "401_AUTHENTICATION_FAILED",
	"PermissionDeniedError":       "403_PERMISSION_DENIED",
	"ContentPolicyViolationError": "400_CONTENT_POLICY_VIOLATION",
	"UnsupportedParamsError":      "400_INVALID_PARAMETER_VALUE",
	"RateLimitError":              "429_RATE_LIMIT_EXCEEDED",
	"NotFoundError":               "404_RESOURCE_NOT_FOUND",
	"ServiceUnavailableError":     "503_PROVIDER_OVERLOADED",
	"InternalServerError":         "500_PROVIDER_INTERNAL_ERROR",
	"BadGatewayError":             "500_PROVIDER_INTERNAL_ERROR",
	"BadRequestError":             "400_INVALID_REQUEST",
	"UnprocessableEntityError":    "400_INVALID_REQUEST",
}

// NormalizedError is the failure's stable code, for dashboards to group failures by, as LiteLLM's
// normalize_error: what the message says, then an overloaded status, then the LiteLLM exception
// class it names, then its status. A class whose message is the proxy's own wording goes first.
func NormalizedError(status int, class, message string) string {
	if code, ok := normalizedByClass[class]; ok {
		return code
	}
	for _, n := range normalizedByMessage {
		if n.pattern.MatchString(message) {
			return n.code
		}
	}
	if status == 529 {
		return "503_PROVIDER_OVERLOADED"
	}
	if code, ok := classTable[class]; ok {
		return code
	}
	return cmp.Or(normalizedByStatus[status], "UNCLASSIFIED")
}

// providerErrorCode is the provider's own error code, if any.
func providerErrorCode(err error) string {
	if e, ok := errors.AsType[*hook.ServiceError](err); ok {
		return e.ProviderCode()
	}
	return ""
}

// chatRequesterMetadata is the requester metadata LiteLLM logs for a Chat Completions call. Its
// "metadata" is the proxy's own metadata there, so the snapshot carries what the proxy wrote into
// it before (add_litellm_data_to_request): the client's request headers and whether a client OAuth
// token was used, next to the client's own keys less the ones the proxy owns.
func chatRequesterMetadata(req *hook.Request, client map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range client {
		if !hook.ProxyOwnedMetadataKey(k) {
			out[k] = v
		}
	}
	out["headers"] = redactedHeaders(req.Headers, req.Host)
	out["used_client_oauth_token"] = false
	return out
}

// keyHeaders are the headers LiteLLM reads a key from (SpecialHeaders), which clean_headers
// leaves out of the headers it keeps.
var keyHeaders = []string{
	"authorization", "api-key", "x-api-key", "x-goog-api-key", "ocp-apim-subscription-key",
	"x-litellm-api-key", "x-mcp-auth", "x-mcp-servers", "x-mcp-access-groups",
}

// credentialHeaders are the headers whose values LiteLLM masks in the logged copy
// (redact_credential_headers), with or without an x-pass- prefix.
var credentialHeaders = []string{
	"authorization", "api-key", "x-api-key", "x-goog-api-key", "ocp-apim-subscription-key",
	"x-litellm-api-key", "cookie", "proxy-authorization", "x-amz-security-token",
}

// credentialWords are the words of a header's name that make it a credential's, though LiteLLM
// logs it as it came (X-Auth-Token, X-Access-Token): meteor-llm keeps tokens out of its logs.
// A count (x-max-tokens) is not one.
var credentialWords = []string{"token", "secret", "password", "passwd", "credential", "credentials", "auth", "apikey"}

// isCredentialHeader reports whether the value of the header (lowercased name) is masked in the
// logged copy.
func isCredentialHeader(name string) bool {
	name = strings.TrimPrefix(name, "x-pass-")
	if slices.Contains(credentialHeaders, name) {
		return true
	}
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range words {
		if slices.Contains(credentialWords, w) || w == "key" && i > 0 && words[i-1] == "api" {
			return true
		}
	}
	return false
}

// redactedHeaders are the request headers as LiteLLM logs them (clean_headers, then
// redact_credential_headers): lowercased, one value each (the last), without the headers
// keptHeader leaves out, and with credentials masked.
func redactedHeaders(h http.Header, host string) map[string]any {
	out := map[string]any{}
	if host != "" {
		out["host"] = host
	}
	for name, values := range redactedHeader(h) {
		if len(values) > 0 {
			out[strings.ToLower(name)] = values[len(values)-1]
		}
	}
	return out
}

// customHeaders are the client's x- headers as LiteLLM's enterprise logging records them
// (requester_custom_headers): from the headers it logs, so lowercased, one value each and with
// credentials masked.
func customHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for name, v := range redactedHeaders(h, "") {
		if s, ok := v.(string); ok && strings.HasPrefix(name, "x-") {
			out[name] = s
		}
	}
	return out
}

// redactedHeader is h without the headers keptHeader leaves out, and with the value of every
// credential header masked: the request headers a callback may see.
func redactedHeader(h http.Header) http.Header {
	out := http.Header{}
	for name, values := range h {
		lower := strings.ToLower(name)
		switch {
		case len(values) == 0 || !keptHeader(lower):
		case isCredentialHeader(lower):
			out[name] = []string{redactedValue}
		default:
			out[name] = slices.Clone(values)
		}
	}
	return out
}

// redactedValue is what LiteLLM logs in place of a credential (REDACTED_HEADER_VALUE).
const redactedValue = "***REDACTED***"

// keptHeader reports whether LiteLLM's clean_headers keeps the header (lowercased name): it leaves
// out the key headers, the message redaction opt-out and the MCP credential headers.
func keptHeader(name string) bool {
	return !slices.Contains(keyHeaders, name) && name != "litellm-disable-message-redaction" &&
		!strings.HasPrefix(name, "x-mcp-")
}

// ChatStreamOptions is the stream_options LiteLLM's proxy sends a Chat Completions stream with
// (stream_usage_tracking_updates): the client's, with include_usage turned on, so the proxy learns
// what the stream used whether the client asked for it or not.
func ChatStreamOptions(client any) map[string]any {
	opts := map[string]any{}
	if m, ok := client.(map[string]any); ok {
		maps.Copy(opts, m)
	}
	opts["include_usage"] = true
	return opts
}

// chatLoggedResponse is a Chat Completions response as LiteLLM logs its ModelResponse: its
// system_fingerprint, and each message's function_call and tool_calls, are null when it has none.
func chatLoggedResponse(resp map[string]any) map[string]any {
	out := maps.Clone(resp)
	if _, ok := out["system_fingerprint"]; !ok {
		out["system_fingerprint"] = nil
	}
	choices, ok := out["choices"].([]any)
	if !ok {
		return out
	}
	list := make([]any, len(choices))
	for i, c := range choices {
		list[i] = c
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		msg, ok := choice["message"].(map[string]any)
		if !ok {
			continue
		}
		choice, msg = maps.Clone(choice), maps.Clone(msg)
		for _, k := range []string{"function_call", "tool_calls"} {
			if _, ok := msg[k]; !ok {
				msg[k] = nil
			}
		}
		choice["message"] = msg
		list[i] = choice
	}
	out["choices"] = list
	return out
}
