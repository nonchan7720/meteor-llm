// Package hook defines the request lifecycle shared by callbacks and guardrails: the request a hook sees,
// the call types, and the optional hook interfaces a callback implements (LiteLLM's CustomLogger).
//
// A callback implements only the hooks it needs; the proxy calls a hook only on the callbacks that
// implement its interface, as LiteLLM calls only the methods a CustomLogger subclass overrides.
package hook

import (
	"context"
	"net/http"
	"slices"
	"time"
)

// CallType names the API a request goes through (LiteLLM's CallTypes).
type CallType string

const (
	// CallTypeResponses is POST /v1/responses.
	CallTypeResponses CallType = "aresponses"
	// CallTypeGetResponses is GET /v1/responses/{id}.
	CallTypeGetResponses CallType = "aget_responses"
	// CallTypeDeleteResponses is DELETE /v1/responses/{id}.
	CallTypeDeleteResponses CallType = "adelete_responses"
	// CallTypeCancelResponses is POST /v1/responses/{id}/cancel.
	CallTypeCancelResponses CallType = "acancel_responses"
	// CallTypeListInputItems is GET /v1/responses/{id}/input_items.
	CallTypeListInputItems CallType = "alist_input_items"
	// CallTypeCompletion is POST /v1/chat/completions.
	CallTypeCompletion CallType = "acompletion"
	// CallTypeAnthropicMessages is POST /v1/messages.
	CallTypeAnthropicMessages CallType = "anthropic_messages"
	// CallTypeAnthropicCountTokens is POST /v1/messages/count_tokens.
	CallTypeAnthropicCountTokens CallType = "anthropic_count_tokens"
	// CallTypeSystemOne is POST /v1/systemone: TypeSafe's System One (Jev) decisions.
	CallTypeSystemOne CallType = "asystemone"
	// CallTypePassThrough is what LiteLLM logs POST /apply_guardrail as.
	CallTypePassThrough CallType = "pass_through_endpoint"
)

// UserAPIKeyAuth is what authentication resolved about the caller (LiteLLM's UserAPIKeyAuth).
type UserAPIKeyAuth struct {
	// APIKeyHash is the SHA-256 of the key the caller presented (empty without authentication).
	APIKeyHash string
	KeyAlias   string
	UserID     string
	TeamID     string
	EndUserID  string
	// UserRole is RoleProxyAdmin for a master key, else empty.
	UserRole string
	// KeyMetadata is the virtual key's metadata (nil for the master key or no key).
	KeyMetadata map[string]any
}

// RoleProxyAdmin is the role of a master key (LiteLLM's LitellmUserRoles.PROXY_ADMIN).
const RoleProxyAdmin = "proxy_admin"

// Request is the request a hook sees (LiteLLM's `data` dict plus the call's context).
//
// Body is the JSON body the client sent, decoded with json.Decoder.UseNumber; hooks may rewrite it in
// place, and what they leave is what is sent upstream. Metadata is LiteLLM's `litellm_metadata`: the
// proxy moves the client's `guardrails` and `litellm_metadata` fields there, so they never reach the
// provider.
type Request struct {
	CallType CallType
	// Route is the HTTP route, e.g. "/v1/responses".
	Route    string
	Body     map[string]any
	Metadata map[string]any
	Headers  http.Header
	// Host is the Host header the client sent, which Go keeps out of Headers.
	Host string
	// CallID is the litellm_call_id of this request.
	CallID string
	// TraceID is the trace the request is part of (litellm_trace_id): its own call id, unless it was
	// made for another (an auto router's classifier call is its parent's).
	TraceID string
	// RoutingDecision is how an auto router routed the request (metadata.routing_decision), nil when
	// none did.
	RoutingDecision map[string]any
	Auth            UserAPIKeyAuth
	// Model is the model name the client asked for (the model group).
	Model  string
	Stream bool
	// StartTime is when the proxy received the request.
	StartTime time.Time

	// AppliedGuardrails are the guardrails that ran on this request, in order.
	AppliedGuardrails []string
	// UnknownGuardrails are those of AppliedGuardrails that are none of the config: names only the client says.
	UnknownGuardrails []string
	// GuardrailInformation records each guardrail run, for the logging payload.
	GuardrailInformation []GuardrailInformation
	// Masked is what the guardrails masked of the request and its answer, as it was written: no log has it.
	Masked []string
	// AnswerMasked is whether one rewrote the answer.
	AnswerMasked bool
	// SentUnmasked is whether the provider was sent the request before a guardrail masked it (during_call): its
	// answer may repeat what was masked.
	SentUnmasked bool
	// Block is the refusal of the request, or of its answer, by a guardrail; nil when none refused it.
	// Nothing the client or the model wrote in a refused call is logged (see callback.Manager).
	Block *Block
	// LogRefusals are what the logging_only guardrails refused of the call, on the copy they check: the first
	// refusal of the request and the first of the answer. They do not stop the call (see LoggedBlock).
	LogRefusals []Block
}

// Block is a guardrail's refusal of a request or of its answer.
type Block struct {
	// GuardrailName is empty for a call whose log could not be checked, which is taken for refused.
	GuardrailName string
	// Mode is when the guardrail ran: pre_call, during_call, post_call or logging_only.
	Mode string
	// Answer is whether it refused the answer, not the request.
	Answer bool
	// Texts are the texts it refused, as it was given them.
	Texts []string
	// Err is the refusal as the call fails with it, which says why; nil when the call does not fail.
	Err error
}

// Refuse records the block b. The first one is kept: it is what stopped the call.
func (r *Request) Refuse(b Block) {
	if r.Block == nil {
		r.Block = &b
	}
}

// RefuseLog records the block b of a logging_only guardrail.
func (r *Request) RefuseLog(b Block) {
	if !slices.ContainsFunc(r.LogRefusals, func(of Block) bool { return of.Answer == b.Answer }) {
		r.LogRefusals = append(r.LogRefusals, b)
	}
}

// LoggedBlock is the block of a call in its log, of which logging_only guardrails refused refusals: the first of
// them, with the texts of all. It is nil when they refused nothing.
func LoggedBlock(refusals []Block) *Block {
	if len(refusals) == 0 {
		return nil
	}
	b := refusals[0]
	b.Texts = nil
	for _, refusal := range refusals {
		b.Texts = append(b.Texts, refusal.Texts...)
	}
	return &b
}

// AddAppliedGuardrail records that the named guardrail ran.
func (r *Request) AddAppliedGuardrail(name string) {
	if slices.Contains(r.AppliedGuardrails, name) {
		return
	}
	r.AppliedGuardrails = append(r.AppliedGuardrails, name)
}

// GuardrailStatus is the outcome of one guardrail run (LiteLLM's GuardrailStatus).
type GuardrailStatus string

const (
	GuardrailSuccess         GuardrailStatus = "success"
	GuardrailFlagged         GuardrailStatus = "guardrail_flagged"
	GuardrailIntervened      GuardrailStatus = "guardrail_intervened"
	GuardrailFailedToRespond GuardrailStatus = "guardrail_failed_to_respond"
	GuardrailNotRun          GuardrailStatus = "not_run"
)

// GuardrailInformation records one guardrail run (LiteLLM's StandardLoggingGuardrailInformation).
type GuardrailInformation struct {
	GuardrailName string `json:"guardrail_name"`
	// GuardrailProvider is null for a run that did not call the provider.
	GuardrailProvider *string         `json:"guardrail_provider"`
	GuardrailMode     string          `json:"guardrail_mode"`
	GuardrailResponse any             `json:"guardrail_response,omitempty"`
	GuardrailStatus   GuardrailStatus `json:"guardrail_status"`
	StartTime         float64         `json:"start_time"`
	EndTime           float64         `json:"end_time"`
	Duration          float64         `json:"duration"`
	MaskedEntityCount map[string]int  `json:"masked_entity_count"`
	GuardrailDetail
}

// GuardrailDetail is what a guardrail's provider reported of a run beside its verdict (LiteLLM's
// GuardrailTracingDetail).
type GuardrailDetail struct {
	// ViolationCategories are the names of the policies that blocked, never what the user wrote.
	ViolationCategories []string `json:"violation_categories,omitempty"`
	GuardrailAction     string   `json:"guardrail_action,omitempty"`
	// GuardrailUsage are the units the provider bills, by counter.
	GuardrailUsage map[string]int64 `json:"guardrail_usage,omitempty"`
	// GuardrailCost is what they cost in USD, nil when they were not priced; a counter without a
	// price is null in GuardrailCostByUnit.
	GuardrailCost       *float64            `json:"guardrail_cost,omitempty"`
	GuardrailCostByUnit map[string]*float64 `json:"guardrail_cost_by_unit,omitempty"`
	// Region is the provider's region, by which the units are priced.
	Region string `json:"-"`
}

// PreCallHook runs before the request goes upstream (async_pre_call_hook). It may rewrite req.Body;
// returning an error rejects the request.
type PreCallHook interface {
	PreCall(ctx context.Context, req *Request) error
}

// ModerationHook runs while the request is upstream (async_moderation_hook, the during_call event).
// It can only reject: an error cancels the upstream call.
type ModerationHook interface {
	Moderation(ctx context.Context, req *Request) error
}

// PostCallSuccessHook runs on a successful non-streaming response (async_post_call_success_hook). It
// may rewrite resp in place; returning an error replaces the response with that error.
type PostCallSuccessHook interface {
	PostCallSuccess(ctx context.Context, req *Request, resp map[string]any) error
}

// PostCallFailureHook runs when the call failed (async_post_call_failure_hook). Returning a non-nil
// *HTTPError replaces the error sent to the client.
type PostCallFailureHook interface {
	PostCallFailure(ctx context.Context, req *Request, err error) *HTTPError
}

// ResponseHeadersHook returns headers to add to the client response, on success and on failure
// (async_post_call_response_headers_hook). resp is nil on failure.
type ResponseHeadersHook interface {
	ResponseHeaders(ctx context.Context, req *Request, resp map[string]any) map[string]string
}

// Closer is called once when the proxy shuts down, after in-flight requests (async_close_proxy).
type Closer interface {
	Close(ctx context.Context) error
}
