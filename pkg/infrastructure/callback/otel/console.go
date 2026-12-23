package otel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
)

// Console is how spans are printed to standard output, where no text of a call is readable.
type Console struct {
	// Seal encrypts a value.
	Seal func(string) string
	// KnownModel reports whether a model's name is one of the config or of the cost map: any other is a word that
	// the client or the provider chose, a key sent as the model for one, and is encrypted.
	KnownModel func(string) bool
}

// sealedExporter prints spans whose values that may hold a text of a client, a model or a provider are encrypted.
type sealedExporter struct {
	sdktrace.SpanExporter
	Console
}

// exporter prints spans to w.
func (c Console) exporter(w io.Writer) (sdktrace.SpanExporter, error) {
	exp, err := stdouttrace.New(stdouttrace.WithWriter(w))
	if err != nil {
		return nil, err
	}
	return sealedExporter{SpanExporter: exp, Console: c}, nil
}

// ExportSpans prints spans. It runs in a goroutine of OpenTelemetry's, whose panic the Go runtime would print with
// its value: it is an error instead, which goes to the proxy's log.
func (e sealedExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("printing the spans panicked: %v", r)
		}
	}()
	sealed := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		sealed[i] = sealedSpan{ReadOnlySpan: s, Console: e.Console}
	}
	return e.SpanExporter.ExportSpans(ctx, sealed)
}

// sealedSpan is a span as it is printed. Its name, its times, its ids, its resource and its scope are the
// proxy's own.
type sealedSpan struct {
	sdktrace.ReadOnlySpan
	Console
}

// Attributes are the span's, encrypted but for those of plainAttributes, and the trace state its caller sent.
func (s sealedSpan) Attributes() []attribute.KeyValue {
	out := s.sealed(s.ReadOnlySpan.Attributes())
	if state := s.ReadOnlySpan.SpanContext().TraceState().String(); state != "" {
		out = append(out, attribute.String("tracestate", s.Seal(state)))
	}
	return out
}

// SpanContext is the span's without the trace state, which is the caller's text (see Attributes).
func (s sealedSpan) SpanContext() trace.SpanContext {
	return s.ReadOnlySpan.SpanContext().WithTraceState(trace.TraceState{})
}

// Parent is the span's without the trace state.
func (s sealedSpan) Parent() trace.SpanContext {
	return s.ReadOnlySpan.Parent().WithTraceState(trace.TraceState{})
}

// Status is the span's, its description encrypted.
func (s sealedSpan) Status() sdktrace.Status {
	status := s.ReadOnlySpan.Status()
	if status.Description != "" {
		status.Description = s.Seal(status.Description)
	}
	return status
}

// Events are the span's, encrypted.
func (s sealedSpan) Events() []sdktrace.Event {
	out := slices.Clone(s.ReadOnlySpan.Events())
	for i := range out {
		out[i].Attributes = s.sealed(out[i].Attributes)
	}
	return out
}

// Links are the span's, encrypted.
func (s sealedSpan) Links() []sdktrace.Link {
	out := slices.Clone(s.ReadOnlySpan.Links())
	for i := range out {
		out[i].Attributes = s.sealed(out[i].Attributes)
		out[i].SpanContext = out[i].SpanContext.WithTraceState(trace.TraceState{})
	}
	return out
}

// plain is whether a value is printed as it is.
type plain func(Console, attribute.Value) bool

// plainAttributes are the attributes printed as they are, when they are what they are to be: a name of the config
// or of the code, a count, a code or an id. Any other is encrypted.
var plainAttributes = map[attribute.Key]plain{
	// of the config
	"server.address": name, "server.port": number, "guardrail_name": anything, "guardrail_mode": anything,
	"gen_ai.request.model": model, "gen_ai.response.model": model,
	// of the code
	"gen_ai.system": name, "gen_ai.operation.name": name, "llm.request.type": name, "llm.is_streaming": name,
	"error.type": matches(`[A-Za-z]{0,64}(Error|Exception|Timeout)`), "error.llm_provider": name, "openinference.span.kind": name, "guardrail_status": name,
	// of the virtual key, as its admin made it
	"metadata.user_api_key_hash": name, "metadata.user_api_key_alias": name, "metadata.user_api_key_user_id": name,
	"metadata.user_api_key_team_id": name,
	"gen_ai.request.max_tokens":     number, "gen_ai.request.temperature": number, "gen_ai.request.top_p": number,
	"gen_ai.usage.total_tokens": number, "gen_ai.usage.output_tokens": number, "gen_ai.usage.input_tokens": number,
	"http.response.status_code": number, "error.code": matches(`[0-9]{3}`),
	"litellm.call_id": matches(uuid),
	// the ids of OpenAI and Azure, of Anthropic and Bedrock, and those the proxy makes
	"gen_ai.response.id":             matches(uuid + `|resp_[0-9a-f]{1,64}|msg_(bdrk_)?[0-9A-Za-z]{24}|chatcmpl-([0-9A-Za-z]{29}|` + uuid + `)`),
	"gen_ai.response.finish_reasons": finished,
}

const uuid = `[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`

func anything(Console, attribute.Value) bool { return true }

func name(_ Console, v attribute.Value) bool {
	return v.Type() == attribute.STRING && logseal.IsName(v.AsString())
}

func model(c Console, v attribute.Value) bool {
	return v.Type() == attribute.STRING && c.KnownModel(v.AsString())
}

func number(_ Console, v attribute.Value) bool {
	return v.Type() == attribute.INT64 || v.Type() == attribute.FLOAT64
}

func matches(pattern string) plain {
	whole := regexp.MustCompile(`^(` + pattern + `)$`)
	return func(_ Console, v attribute.Value) bool {
		return v.Type() == attribute.STRING && whole.MatchString(v.AsString())
	}
}

// endings are the statuses of the Responses API and the stop reasons of the Messages API.
var endings = []string{
	"cancelled", "completed", "failed", "in_progress", "incomplete", "queued",
	"end_turn", "max_tokens", "model_context_window_exceeded", "pause_turn", "refusal", "stop_sequence", "tool_use",
}

// finished is a JSON list of endings.
func finished(_ Console, v attribute.Value) bool {
	var list []string
	return v.Type() == attribute.STRING && json.Unmarshal([]byte(v.AsString()), &list) == nil &&
		!slices.ContainsFunc(list, func(s string) bool { return !slices.Contains(endings, s) })
}

// counts are the fields of a usage that are printed when they are numbers, and those that hold such fields.
var counts = []string{
	"accepted_prediction_tokens", "audio_tokens", "cache_creation_input_tokens", "cache_creation_tokens",
	"cache_read_input_tokens", "cache_write_tokens", "cached_tokens", "completion_tokens", "completion_tokens_details",
	"image_tokens", "initial_prompt_tokens", "input_tokens", "input_tokens_details", "output_tokens",
	"output_tokens_details", "prompt_tokens", "prompt_tokens_details", "reasoning_tokens", "rejected_prediction_tokens",
	"text_tokens", "thinking_tokens", "total_tokens", "video_tokens", "web_search_requests",
}

func isCount(v any) bool {
	switch v.(type) {
	case nil, bool, json.Number:
		return true
	}
	return false
}

func (s sealedSpan) sealed(attrs []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, len(attrs))
	for i, a := range attrs {
		out[i] = a
		keep := plainAttributes[a.Key]
		switch {
		case keep != nil && keep(s.Console, a.Value):
		case a.Key == "hidden_params":
			out[i].Value = attribute.StringValue(s.object(a.Value.String(), s.hidden))
		case a.Key == "metadata.usage_object":
			out[i].Value = attribute.StringValue(s.object(a.Value.String(), s.usage))
		default:
			out[i].Value = attribute.StringValue(s.Seal(a.Value.String()))
		}
	}
	return out
}

// object is the JSON object text as print shows its fields, and encrypted whole when it is none.
func (s sealedSpan) object(text string, print func(map[string]any) map[string]any) string {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var fields map[string]any
	if dec.Decode(&fields) != nil || fields == nil {
		return s.Seal(text)
	}
	b, err := json.Marshal(print(fields))
	if err != nil {
		return s.Seal(text)
	}
	return string(b)
}

// hidden are the hidden params as they are printed. Their fields are the proxy's own.
func (s sealedSpan) hidden(fields map[string]any) map[string]any {
	for field, v := range fields {
		known := v == nil
		switch field {
		case "model_id":
			known = true // the deployment's, of the config
		case "litellm_model_name":
			name, ok := v.(string)
			known = known || ok && s.KnownModel(name)
		case "response_cost", "litellm_overhead_time_ms":
			known = isCount(v)
		}
		if !known {
			fields[field] = s.sealJSON(v)
		}
	}
	return fields
}

// usage are the fields of a usage as they are printed: the counts, and what else the provider wrote, whose names
// are its own too, as one encrypted value.
func (s sealedSpan) usage(fields map[string]any) map[string]any {
	out, other := map[string]any{}, map[string]any{}
	for field, v := range fields {
		inner, nested := v.(map[string]any)
		switch known := slices.Contains(counts, field); {
		case known && nested:
			out[field] = s.usage(inner)
		case known && isCount(v):
			out[field] = v
		default:
			other[field] = v
		}
	}
	if len(other) > 0 {
		out["other"] = s.sealJSON(other)
	}
	return out
}

func (s sealedSpan) sealJSON(v any) string {
	if text, ok := v.(string); ok {
		return s.Seal(text)
	}
	b, err := json.Marshal(v)
	if err != nil {
		// nothing that was decoded from JSON
		return s.Seal("")
	}
	return s.Seal(string(b))
}
