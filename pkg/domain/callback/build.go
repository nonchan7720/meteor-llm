package callback

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// PayloadInput is what a StandardLoggingPayload is built from.
type PayloadInput struct {
	Request *hook.Request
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
}

// contentKeys are the request fields that are the conversation or the proxy's own, not model
// parameters.
var contentKeys = map[string]bool{
	"model": true, "messages": true, "input": true, "instructions": true, "system": true,
	"guardrails": true, "litellm_metadata": true, "metadata": true,
}

// NewPayload builds the StandardLoggingPayload of a call (LiteLLM's get_standard_logging_object_payload).
func NewPayload(in PayloadInput) *StandardLoggingPayload {
	req := in.Request
	if req == nil {
		req = &hook.Request{}
	}
	userAgent := req.Headers.Get("User-Agent")
	p := &StandardLoggingPayload{
		ID:                 req.CallID,
		TraceID:            req.CallID,
		LiteLLMCallID:      req.CallID,
		CallType:           string(req.CallType),
		Stream:             req.Stream,
		Status:             StatusSuccess,
		CustomLLMProvider:  in.Provider,
		StartTime:          seconds(in.StartTime),
		EndTime:            seconds(in.EndTime),
		Model:              in.UpstreamModel,
		ModelGroup:         req.Model,
		ModelID:            in.ModelID,
		APIBase:            in.APIBase,
		RequestTags:        tags(req.Metadata),
		EndUser:            req.Auth.EndUserID,
		RequesterIPAddress: in.RequesterIP,
		UserAgent:          userAgent,
		Messages:           messages(req),
		ModelParameters:    map[string]any{},
		GuardrailInfo:      req.GuardrailInformation,
		Metadata: Metadata{
			UserAPIKeyHash:         req.Auth.APIKeyHash,
			UserAPIKeyAlias:        req.Auth.KeyAlias,
			UserAPIKeyUserID:       req.Auth.UserID,
			UserAPIKeyTeamID:       req.Auth.TeamID,
			UserAPIKeyEndUserID:    req.Auth.EndUserID,
			UserAPIKeyRequestRoute: req.Route,
			RequesterIPAddress:     in.RequesterIP,
			UserAgent:              userAgent,
			RequesterMetadata:      req.Metadata,
			AppliedGuardrails:      req.AppliedGuardrails,
		},
		HiddenParams: HiddenParams{ModelID: in.ModelID, APIBase: in.APIBase, LiteLLMModelName: in.UpstreamModel},
	}
	if p.Model == "" {
		p.Model = req.Model
	}
	if !in.StartTime.IsZero() && !in.EndTime.IsZero() {
		p.ResponseTime = in.EndTime.Sub(in.StartTime).Seconds()
	}
	p.CompletionStartTime = p.EndTime
	if !in.CompletionStartTime.IsZero() {
		p.CompletionStartTime = seconds(in.CompletionStartTime)
	}
	for k, v := range req.Body {
		if !contentKeys[k] {
			p.ModelParameters[k] = v
		}
	}
	p.StatusFields = StatusFields{LLMAPIStatus: StatusSuccess, GuardrailStatus: AggregateGuardrailStatus(req.GuardrailInformation)}

	if in.Response != nil {
		p.Response = in.Response
		if id, ok := in.Response["id"].(string); ok {
			p.HiddenParams.ProviderResponseID = id
		}
		if usage, ok := in.Response["usage"].(map[string]any); ok {
			p.PromptTokens = intOf(usage["input_tokens"])
			p.CompletionTokens = intOf(usage["output_tokens"])
			p.TotalTokens = intOf(usage["total_tokens"])
			if p.TotalTokens == 0 {
				p.TotalTokens = p.PromptTokens + p.CompletionTokens
			}
			p.Metadata.UsageObject = usage
			p.HiddenParams.UsageObject = usage
		}
	}
	if in.Err != nil {
		p.Status = StatusFailure
		p.StatusFields.LLMAPIStatus = StatusFailure
		code, message := errorCode(in.Err)
		errStr := in.Err.Error()
		p.ErrorStr = &errStr
		p.ErrorInformation = &ErrorInformation{
			ErrorCode:    strconv.Itoa(code),
			ErrorClass:   errorClass(in.Err),
			LLMProvider:  in.Provider,
			ErrorMessage: message,
		}
	}
	return p
}

func seconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixNano()) / float64(time.Second)
}

func tags(metadata map[string]any) []string {
	var out []string
	switch v := metadata["tags"].(type) {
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

// messages is the conversation of the request: Anthropic's messages, or the Responses API's input.
func messages(req *hook.Request) any {
	if m, ok := req.Body["messages"]; ok {
		return m
	}
	return req.Body["input"]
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

func errorCode(err error) (int, string) {
	if e, ok := errors.AsType[*hook.HTTPError](err); ok {
		msg, _ := e.MessageAndFields()
		return e.StatusCode, msg
	}
	if e, ok := errors.AsType[*hook.ServiceError](err); ok {
		return e.StatusCode, e.Message
	}
	if e, ok := errors.AsType[*hook.GuardrailRaisedError](err); ok {
		if e.StatusCode == 0 {
			return http.StatusBadRequest, e.Message
		}
		return e.StatusCode, e.Message
	}
	return http.StatusInternalServerError, err.Error()
}

func errorClass(err error) string {
	t := reflect.TypeOf(err)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Name()
}
