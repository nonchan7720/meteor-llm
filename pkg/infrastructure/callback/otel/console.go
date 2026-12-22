package otel

import (
	"context"
	"encoding/json"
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

// sealedExporter prints spans whose values that may hold a text of a client or a model are encrypted.
type sealedExporter struct {
	sdktrace.SpanExporter
	seal func(string) string
}

// consoleExporter prints spans to w, encrypted with seal.
func consoleExporter(w io.Writer, seal func(string) string) (sdktrace.SpanExporter, error) {
	exp, err := stdouttrace.New(stdouttrace.WithWriter(w))
	if err != nil {
		return nil, err
	}
	return sealedExporter{SpanExporter: exp, seal: seal}, nil
}

// ExportSpans prints spans.
func (e sealedExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	sealed := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		sealed[i] = sealedSpan{ReadOnlySpan: s, seal: e.seal}
	}
	return e.SpanExporter.ExportSpans(ctx, sealed)
}

// sealedSpan is a span as it is printed. Its name, its times, its ids, its resource and its scope are the
// proxy's own.
type sealedSpan struct {
	sdktrace.ReadOnlySpan
	seal func(string) string
}

// Attributes are the span's, encrypted but for those of plainAttributes, and the trace state its caller sent.
func (s sealedSpan) Attributes() []attribute.KeyValue {
	out := s.sealed(s.ReadOnlySpan.Attributes())
	if state := s.ReadOnlySpan.SpanContext().TraceState().String(); state != "" {
		out = append(out, attribute.String("tracestate", s.seal(state)))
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
		status.Description = s.seal(status.Description)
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
type plain func(attribute.Value) bool

// plainAttributes are the attributes printed as they are, when they have the shape they are to have: names, ids,
// counts, codes and kinds. Any other is encrypted.
var plainAttributes = map[attribute.Key]plain{
	"server.address": name, "server.port": number,
	"gen_ai.system": name, "gen_ai.operation.name": name, "llm.request.type": name, "llm.is_streaming": name,
	"gen_ai.request.model": name, "gen_ai.response.model": name,
	"gen_ai.request.max_tokens": number, "gen_ai.request.temperature": number, "gen_ai.request.top_p": number,
	"gen_ai.usage.total_tokens": number, "gen_ai.usage.output_tokens": number, "gen_ai.usage.input_tokens": number,
	"gen_ai.response.id": id, "litellm.call_id": id, "gen_ai.response.finish_reasons": names,
	"error.code": code, "error.type": name, "error.llm_provider": name, "http.response.status_code": number,
	"metadata.user_api_key_hash": name, "metadata.user_api_key_alias": name, "metadata.user_api_key_user_id": name,
	"metadata.user_api_key_team_id": name,
	// the guardrail's are the config's words
	"openinference.span.kind": name, "guardrail_name": anything, "guardrail_mode": anything, "guardrail_status": name,
}

// partlySealed are the attributes that are JSON objects, printed with some of their values encrypted.
var partlySealed = map[attribute.Key]func(field string, v any) bool{
	"hidden_params": func(field string, v any) bool {
		switch field {
		case "model_id", "litellm_model_name":
			s, ok := v.(string)
			return ok && logseal.IsName(s)
		case "response_cost", "litellm_overhead_time_ms":
			return isCount(v)
		}
		return false
	},
	"metadata.usage_object": func(_ string, v any) bool { return isCount(v) },
	"masked_entity_count":   func(_ string, v any) bool { return isCount(v) },
}

func anything(attribute.Value) bool { return true }

func name(v attribute.Value) bool {
	return v.Type() == attribute.STRING && logseal.IsName(v.AsString())
}

func number(v attribute.Value) bool {
	return v.Type() == attribute.INT64 || v.Type() == attribute.FLOAT64
}

// names is a JSON list of names.
func names(v attribute.Value) bool {
	var list []string
	return v.Type() == attribute.STRING && json.Unmarshal([]byte(v.AsString()), &list) == nil &&
		!slices.ContainsFunc(list, func(s string) bool { return !logseal.IsName(s) })
}

var statusCode = regexp.MustCompile(`^[0-9]{3}$`)

// code is a status code: a provider's own code is its text.
func code(v attribute.Value) bool {
	return v.Type() == attribute.STRING && statusCode.MatchString(v.AsString())
}

// madeID is an id of the proxy (a UUID) or of a provider's answer.
var madeID = regexp.MustCompile(`^([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|(resp|msg|chatcmpl)[_-][A-Za-z0-9_=-]{1,512})$`)

func id(v attribute.Value) bool {
	return v.Type() == attribute.STRING && madeID.MatchString(v.AsString())
}

func isCount(v any) bool {
	switch v.(type) {
	case nil, bool, json.Number:
		return true
	}
	return false
}

func (s sealedSpan) sealed(attrs []attribute.KeyValue) []attribute.KeyValue {
	routed := isRouted(attrs)
	out := make([]attribute.KeyValue, len(attrs))
	for i, a := range attrs {
		out[i] = a
		keep, partly := plainAttributes[a.Key], partlySealed[a.Key]
		switch {
		case !routed && strings.HasSuffix(string(a.Key), ".model"):
			// the name of no deployment is the client's word
			out[i].Value = attribute.StringValue(s.seal(a.Value.String()))
		case keep != nil && keep(a.Value):
		case partly != nil:
			out[i].Value = attribute.StringValue(s.object(a.Value.String(), partly))
		default:
			out[i].Value = attribute.StringValue(s.seal(a.Value.String()))
		}
	}
	return out
}

// isRouted is whether a deployment of the config was picked for the call whose attributes are attrs.
func isRouted(attrs []attribute.KeyValue) bool {
	for _, a := range attrs {
		if a.Key == "hidden_params" {
			var hidden struct {
				ModelID string `json:"model_id"`
			}
			return json.Unmarshal([]byte(a.Value.AsString()), &hidden) == nil && hidden.ModelID != ""
		}
	}
	return false
}

// object is the JSON object text with the values keep does not keep encrypted, and whole when it is none.
func (s sealedSpan) object(text string, keep func(field string, v any) bool) string {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var fields map[string]any
	if dec.Decode(&fields) != nil || !s.sealFields(fields, keep) {
		return s.seal(text)
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return s.seal(text)
	}
	return string(b)
}

// sealFields encrypts the values of fields, at any depth, that keep does not keep; false when a field's own name
// may be a text.
func (s sealedSpan) sealFields(fields map[string]any, keep func(field string, v any) bool) bool {
	for field, v := range fields {
		if !logseal.IsName(field) {
			return false
		}
		if inner, ok := v.(map[string]any); ok {
			if !s.sealFields(inner, keep) {
				return false
			}
			continue
		}
		if v == nil || keep(field, v) {
			continue
		}
		text, ok := v.(string)
		if !ok {
			b, err := json.Marshal(v)
			if err != nil {
				return false
			}
			text = string(b)
		}
		fields[field] = s.seal(text)
	}
	return true
}
