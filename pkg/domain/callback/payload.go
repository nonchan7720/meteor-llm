package callback

import "github.com/nonchan7720/meteor-llm/pkg/domain/hook"

// Status is whether the call succeeded.
type Status string

const (
	StatusSuccess Status = "success"
	StatusFailure Status = "failure"
)

// StandardLoggingPayload is what every logging callback receives (LiteLLM's StandardLoggingPayload),
// with the same JSON field names so a consumer of LiteLLM's payload reads it unchanged.
//
// Cost tracking is not ported yet: response_cost is always 0.
type StandardLoggingPayload struct {
	ID                  string                      `json:"id"`
	TraceID             string                      `json:"trace_id"`
	LiteLLMCallID       string                      `json:"litellm_call_id"`
	CallType            string                      `json:"call_type"`
	Stream              bool                        `json:"stream"`
	ResponseCost        float64                     `json:"response_cost"`
	Status              Status                      `json:"status"`
	StatusFields        StatusFields                `json:"status_fields"`
	CustomLLMProvider   string                      `json:"custom_llm_provider"`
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
	CacheHit            bool                        `json:"cache_hit"`
	CacheKey            *string                     `json:"cache_key"`
	SavedCacheCost      float64                     `json:"saved_cache_cost"`
	RequestTags         []string                    `json:"request_tags"`
	EndUser             string                      `json:"end_user"`
	RequesterIPAddress  string                      `json:"requester_ip_address"`
	UserAgent           string                      `json:"user_agent"`
	Messages            any                         `json:"messages"`
	Response            any                         `json:"response"`
	ErrorStr            *string                     `json:"error_str"`
	ErrorInformation    *ErrorInformation           `json:"error_information"`
	ModelParameters     map[string]any              `json:"model_parameters"`
	HiddenParams        HiddenParams                `json:"hidden_params"`
	GuardrailInfo       []hook.GuardrailInformation `json:"guardrail_information"`
}

// StatusFields splits the status by source (LiteLLM's StandardLoggingPayloadStatusFields).
type StatusFields struct {
	LLMAPIStatus    Status               `json:"llm_api_status"`
	GuardrailStatus hook.GuardrailStatus `json:"guardrail_status"`
}

// Metadata is StandardLoggingMetadata: who called and what was applied.
type Metadata struct {
	UserAPIKeyHash         string            `json:"user_api_key_hash"`
	UserAPIKeyAlias        string            `json:"user_api_key_alias"`
	UserAPIKeyUserID       string            `json:"user_api_key_user_id"`
	UserAPIKeyTeamID       string            `json:"user_api_key_team_id"`
	UserAPIKeyEndUserID    string            `json:"user_api_key_end_user_id"`
	UserAPIKeyRequestRoute string            `json:"user_api_key_request_route"`
	RequesterIPAddress     string            `json:"requester_ip_address"`
	UserAgent              string            `json:"user_agent"`
	RequesterMetadata      map[string]any    `json:"requester_metadata"`
	RequesterCustomHeaders map[string]string `json:"requester_custom_headers"`
	AppliedGuardrails      []string          `json:"applied_guardrails"`
	UsageObject            map[string]any    `json:"usage_object"`
}

// ErrorInformation describes a failed call (StandardLoggingPayloadErrorInformation).
type ErrorInformation struct {
	ErrorCode    string `json:"error_code"`
	ErrorClass   string `json:"error_class"`
	LLMProvider  string `json:"llm_provider"`
	Traceback    string `json:"traceback"`
	ErrorMessage string `json:"error_message"`
}

// HiddenParams are StandardLoggingHiddenParams.
type HiddenParams struct {
	ModelID               string         `json:"model_id"`
	CacheKey              *string        `json:"cache_key"`
	APIBase               string         `json:"api_base"`
	ResponseCost          float64        `json:"response_cost"`
	LiteLLMOverheadTimeMs float64        `json:"litellm_overhead_time_ms"`
	LiteLLMModelName      string         `json:"litellm_model_name"`
	ProviderResponseID    string         `json:"provider_response_id,omitempty"`
	UsageObject           map[string]any `json:"usage_object"`
}

// AggregateGuardrailStatus is the most severe status of the guardrail runs (LiteLLM's
// _get_status_fields): failed_to_respond, then intervened, then flagged, then success; not_run when
// no guardrail ran.
func AggregateGuardrailStatus(infos []hook.GuardrailInformation) hook.GuardrailStatus {
	rank := map[hook.GuardrailStatus]int{
		hook.GuardrailSuccess:         1,
		hook.GuardrailFlagged:         2,
		hook.GuardrailIntervened:      3,
		hook.GuardrailFailedToRespond: 4,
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
