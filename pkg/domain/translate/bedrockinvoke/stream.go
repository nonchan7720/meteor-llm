package bedrockinvoke

import (
	"maps"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// MessagesEvent is one server-sent event of the Messages API stream the client receives.
type MessagesEvent struct {
	Name string
	Data map[string]any
}

// InvokeStream relays the chunks of InvokeModelWithResponseStream as the Messages API's events, as LiteLLM does:
// Bedrock's invocation metrics become the usage of the chunk carrying them, and message_delta is held back
// until message_stop so its usage can take the input and cache token counts the stream reports at its end.
type InvokeStream struct {
	startUsage map[string]any
	pending    map[string]any
	ended      bool
}

// NewInvokeStream starts the relay of one response stream.
func NewInvokeStream() *InvokeStream { return &InvokeStream{} }

// Chunk relays one chunk (the JSON object of an InvokeModelWithResponseStream chunk), returning the events
// it releases, none or several.
func (s *InvokeStream) Chunk(chunk map[string]any) []MessagesEvent {
	if metrics, ok := chunk["amazon-bedrock-invocationMetrics"]; ok {
		delete(chunk, "amazon-bedrock-invocationMetrics")
		if jsonvalue.Truthy(metrics) {
			chunk["usage"] = metricsUsage(jsonvalue.Map(metrics), jsonvalue.Map(chunk["usage"]))
		}
	}
	var out []MessagesEvent
	switch chunk["type"] {
	case "message_start":
		s.startUsage = jsonvalue.Map(jsonvalue.Map(chunk["message"])["usage"])
		out = s.flush(nil)
	case "message_delta":
		out = s.flush(nil)
		s.pending = chunk
		return out
	case "message_stop":
		s.ended = true
		out = s.flush(jsonvalue.Map(chunk["usage"]))
	case "error":
		s.ended = true
		out = s.flush(nil)
	default:
		out = s.flush(nil)
	}
	return append(out, event(chunk))
}

// Close ends the relay once the stream has ended: the message_delta still held is released, and a stream
// that ended before its message_stop ends with LiteLLM's api_error.
func (s *InvokeStream) Close() []MessagesEvent {
	out := s.flush(nil)
	if !s.ended {
		s.ended = true
		out = append(out, event(map[string]any{
			"type": "error", "error": map[string]any{"type": "api_error", "message": translate.IncompleteStreamMessage},
		}))
	}
	return out
}

// flush releases the message_delta held back, with the input and cache token counts of the message_stop's
// usage (stop, when it is the message_stop that releases it) and the cache counts of message_start it lacks.
func (s *InvokeStream) flush(stop map[string]any) []MessagesEvent {
	if s.pending == nil {
		return nil
	}
	delta := s.pending
	s.pending = nil
	usage := jsonvalue.Map(delta["usage"])
	if usage == nil {
		usage = map[string]any{}
		delta["usage"] = usage
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens"} {
		if v, ok := stop[k]; ok {
			usage[k] = v
		}
	}
	if v, ok := stop["input_tokens"]; ok {
		if !jsonvalue.IsInt(v) {
			v = 0
		}
		usage["input_tokens"] = v
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens", "cache_creation"} {
		if v, ok := s.startUsage[k]; ok {
			if _, has := usage[k]; !has {
				usage[k] = v
			}
		}
	}
	return []MessagesEvent{event(delta)}
}

// metricsUsage is the usage Bedrock's invocation metrics report, under the usage the chunk carries itself.
func metricsUsage(metrics, own map[string]any) map[string]any {
	usage := map[string]any{}
	for metric, key := range map[string]string{
		"inputTokenCount":           "input_tokens",
		"outputTokenCount":          "output_tokens",
		"cacheReadInputTokenCount":  "cache_read_input_tokens",
		"cacheWriteInputTokenCount": "cache_creation_input_tokens",
	} {
		if v, ok := metrics[metric]; ok {
			usage[key] = v
		}
	}
	maps.Copy(usage, own)
	return usage
}

// event is a chunk as the event the client receives, named by its type.
func event(data map[string]any) MessagesEvent {
	name, _ := data["type"].(string)
	if name == "" {
		name = "message"
	}
	return MessagesEvent{Name: name, Data: data}
}

// streamExceptionStatus is the status LiteLLM gives each exception Bedrock ends a response stream with;
// another is a 400.
var streamExceptionStatus = map[string]int{
	"internalServerException":     http.StatusInternalServerError,
	"modelStreamErrorException":   http.StatusFailedDependency,
	"validationException":         http.StatusBadRequest,
	"throttlingException":         http.StatusTooManyRequests,
	"modelTimeoutException":       http.StatusRequestTimeout,
	"serviceUnavailableException": http.StatusServiceUnavailable,
}

// InvokeStreamException is the error of a response stream Bedrock ends with an exception: its
// :exception-type (as the eventstream header names it, "modelStreamErrorException") and its payload,
// quoted whole. The status is LiteLLM's.
func InvokeStreamException(exceptionType string, payload []byte) *hook.HTTPError {
	status, ok := streamExceptionStatus[exceptionType]
	if !ok {
		status = http.StatusBadRequest
	}
	return &hook.HTTPError{StatusCode: status, Class: "BedrockError", Detail: "Bedrock ended the stream with " + exceptionType + ": " + string(payload)}
}
