package callback

import (
	"encoding/json"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Status is whether the call succeeded.
type Status string

const (
	StatusSuccess Status = "success"
	StatusFailure Status = "failure"
)

// StandardLoggingPayload is what every logging callback receives (LiteLLM's StandardLoggingPayload),
// with the same JSON field names so a consumer of LiteLLM's payload reads it unchanged.
//
// response_cost is the cost of a call whose response the proxy read (see pkg/domain/cost), 0 for a
// failure, as LiteLLM's.
type StandardLoggingPayload struct {
	ID            string         `json:"id"`
	TraceID       string         `json:"trace_id"`
	LiteLLMCallID OptionalString `json:"litellm_call_id"`
	CallType      string         `json:"call_type"`
	Stream        OptionalBool   `json:"stream"`
	ResponseCost  float64        `json:"response_cost"`
	// CostBreakdown itemizes response_cost (null when the call was not priced).
	CostBreakdown *cost.Breakdown `json:"cost_breakdown"`
	Status        Status          `json:"status"`
	StatusFields  StatusFields    `json:"status_fields"`
	// CustomLLMProvider is null for a call no deployment was picked for.
	CustomLLMProvider   OptionalString              `json:"custom_llm_provider"`
	TotalTokens         int                         `json:"total_tokens"`
	PromptTokens        int                         `json:"prompt_tokens"`
	CompletionTokens    int                         `json:"completion_tokens"`
	StartTime           float64                     `json:"startTime"`
	EndTime             float64                     `json:"endTime"`
	CompletionStartTime float64                     `json:"completionStartTime"`
	ResponseTime        float64                     `json:"response_time"`
	Model               string                      `json:"model"`
	ModelID             string                      `json:"model_id"`
	ModelGroup          string                      `json:"model_group"`
	APIBase             string                      `json:"api_base"`
	Metadata            Metadata                    `json:"metadata"`
	CacheHit            *bool                       `json:"cache_hit"`
	CacheKey            *string                     `json:"cache_key"`
	SavedCacheCost      float64                     `json:"saved_cache_cost"`
	RequestTags         []string                    `json:"request_tags"`
	EndUser             OptionalString              `json:"end_user"`
	RequesterIPAddress  OptionalString              `json:"requester_ip_address"`
	UserAgent           OptionalString              `json:"user_agent"`
	Messages            any                         `json:"messages"`
	Response            any                         `json:"response"`
	ErrorStr            *string                     `json:"error_str"`
	ErrorInformation    *ErrorInformation           `json:"error_information"`
	ModelParameters     map[string]any              `json:"model_parameters"`
	HiddenParams        HiddenParams                `json:"hidden_params"`
	GuardrailInfo       []hook.GuardrailInformation `json:"guardrail_information"`
	SessionID           string                      `json:"session_id"`
	BuiltInToolsParams  BuiltInToolsParams          `json:"standard_built_in_tools_params"`
}

// BuiltInToolsParams are the provider's built-in tools of the call (StandardBuiltInToolsParams):
// none are tracked, so both are always null.
type BuiltInToolsParams struct {
	WebSearchOptions any `json:"web_search_options"`
	FileSearch       any `json:"file_search"`
	// Null makes the field itself null, as on the row of a call LiteLLM logs as a pass-through.
	Null bool `json:"-"`
}

// MarshalJSON implements json.Marshaler.
func (b BuiltInToolsParams) MarshalJSON() ([]byte, error) {
	if b.Null {
		return []byte("null"), nil
	}
	type fields BuiltInToolsParams
	return json.Marshal(fields(b))
}

// OptionalString is a string that is null in JSON when empty, as LiteLLM's Optional[str] fields are.
type OptionalString string

// MarshalJSON implements json.Marshaler.
func (s OptionalString) MarshalJSON() ([]byte, error) {
	if s == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(s))
}

// OptionalBool is a flag that is null in JSON unless set, as LiteLLM's Optional[bool] fields are.
type OptionalBool bool

// MarshalJSON implements json.Marshaler.
func (b OptionalBool) MarshalJSON() ([]byte, error) {
	if !b {
		return []byte("null"), nil
	}
	return []byte("true"), nil
}

// StatusFields splits the status by source (LiteLLM's StandardLoggingPayloadStatusFields).
type StatusFields struct {
	LLMAPIStatus    Status               `json:"llm_api_status"`
	GuardrailStatus hook.GuardrailStatus `json:"guardrail_status"`
}

// Metadata is StandardLoggingMetadata: who called and what was applied. The Key fields are
// LiteLLM's user_api_key_*: what the key that called is known by, never the key itself.
type Metadata struct {
	KeyHash                OptionalString    `json:"user_api_key_hash"`
	KeyAlias               OptionalString    `json:"user_api_key_alias"`
	KeyUserID              OptionalString    `json:"user_api_key_user_id"`
	KeyTeamID              OptionalString    `json:"user_api_key_team_id"`
	KeyEndUserID           OptionalString    `json:"user_api_key_end_user_id"`
	KeyRequestRoute        string            `json:"user_api_key_request_route"`
	RequesterIPAddress     OptionalString    `json:"requester_ip_address"`
	UserAgent              OptionalString    `json:"user_agent"`
	RequesterMetadata      map[string]any    `json:"requester_metadata"`
	RequesterCustomHeaders map[string]string `json:"requester_custom_headers"`
	AppliedGuardrails      []string          `json:"applied_guardrails"`
	UsageObject            map[string]any    `json:"usage_object"`
	// RoutingDecision is how an auto router routed the call; null when none did, as LiteLLM logs it.
	RoutingDecision map[string]any `json:"routing_decision"`
}

// ErrorInformation describes a failed call (StandardLoggingPayloadErrorInformation); it is there,
// empty, on a success too.
type ErrorInformation struct {
	ErrorCode  string `json:"error_code"`
	ErrorClass string `json:"error_class"`
	// LLMProvider is nil for an exception that names no provider at all (null in LiteLLM's).
	LLMProvider  *string `json:"llm_provider"`
	Traceback    string  `json:"traceback"`
	ErrorMessage string  `json:"error_message"`
	// NormalizedError is the status and kind of the failure, e.g. 400_INVALID_REQUEST.
	NormalizedError OptionalString `json:"normalized_error"`
}

// Provider is the provider the exception names, "" when it names none.
func (e *ErrorInformation) Provider() string {
	if e.LLMProvider == nil {
		return ""
	}
	return *e.LLMProvider
}

// HiddenParams are StandardLoggingHiddenParams.
type HiddenParams struct {
	ModelID  string         `json:"model_id"`
	CacheKey *string        `json:"cache_key"`
	APIBase  OptionalString `json:"api_base"`
	// ResponseCost is null for a call of a guardrail alone.
	ResponseCost *float64 `json:"response_cost"`
	// LiteLLMOverheadTimeMs is null on a failure.
	LiteLLMOverheadTimeMs *float64 `json:"litellm_overhead_time_ms"`
	// LiteLLMModelName is null for a call no deployment was picked for.
	LiteLLMModelName OptionalString `json:"litellm_model_name"`
	// UsageObject is null: the usage is in the metadata.
	UsageObject map[string]any `json:"usage_object"`
}

// AggregateGuardrailStatus is the most severe status of the guardrail runs (LiteLLM's
// _get_status_fields): intervened, then failed_to_respond, then flagged, then success; not_run when
// no guardrail ran.
func AggregateGuardrailStatus(infos []hook.GuardrailInformation) hook.GuardrailStatus {
	rank := map[hook.GuardrailStatus]int{
		hook.GuardrailSuccess:         1,
		hook.GuardrailFlagged:         2,
		hook.GuardrailFailedToRespond: 3,
		hook.GuardrailIntervened:      4,
	}
	out := hook.GuardrailNotRun
	best := 0
	for _, info := range infos {
		if r := rank[info.GuardrailStatus]; r > best {
			best = r
			out = info.GuardrailStatus
		}
	}
	return out
}
