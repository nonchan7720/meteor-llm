// Package otel is LiteLLM's otel callback (OpenTelemetry): each call becomes a `litellm_request`
// span with the gen_ai attributes of the OpenTelemetry semantic conventions.
//
// The exporter comes from the environment as in LiteLLM: OTEL_EXPORTER_OTLP_PROTOCOL or
// OTEL_EXPORTER (console, otlp_http / http/protobuf / http/json, otlp_grpc / grpc), the endpoint
// from OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_ENDPOINT, headers ("k=v,k2=v2") from
// OTEL_EXPORTER_OTLP_HEADERS or OTEL_HEADERS, and the resource from OTEL_SERVICE_NAME,
// OTEL_ENVIRONMENT_NAME, OTEL_MODEL_ID and OTEL_RESOURCE_ATTRIBUTES. A variable set to an empty text
// is used as it is, as LiteLLM's os.getenv does: an empty OTEL_EXPORTER_OTLP_ENDPOINT hides
// OTEL_ENDPOINT, and an empty OTEL_SERVICE_NAME leaves the name to the SDK. callback_settings.otel takes
// message_logging (default true): false leaves the prompts and the responses out of the spans.
//
// A traceparent header on the request puts the span in the caller's trace, and each guardrail run
// becomes a `guardrail` span under it. An endpoint without an exporter sends OTLP/HTTP.
//
// Not ported: the parent "Received Proxy Server Request" span, the raw_gen_ai_request child span,
// metrics, OTel logs and events, and the experimental semconv mode.
package otel

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/batch"
)

// Name is the callback name.
const Name = "otel"

// SpanName is the name of the span of a call.
const SpanName = "litellm_request"

const tracerName = "litellm"

type settings struct {
	MessageLogging *bool `json:"message_logging"`
}

// OpenTelemetry is the otel callback.
type OpenTelemetry struct {
	tp             *sdktrace.TracerProvider
	tracer         trace.Tracer
	messageLogging bool
	logger         *slog.Logger
}

// New builds the callback with the exporter the environment selects.
func New(s callback.Settings, logger *slog.Logger) (*OpenTelemetry, error) {
	exp, err := exporterFromEnv(context.Background())
	if err != nil {
		return nil, fmt.Errorf("otel: %w", err)
	}
	return newLogger(s, sdktrace.WithBatcher(exp), logger)
}

// NewWithExporter builds the callback with an exporter that receives each span as it ends.
func NewWithExporter(s callback.Settings, exp sdktrace.SpanExporter, logger *slog.Logger) (*OpenTelemetry, error) {
	return newLogger(s, sdktrace.WithSyncer(exp), logger)
}

func newLogger(s callback.Settings, processor sdktrace.TracerProviderOption, logger *slog.Logger) (*OpenTelemetry, error) {
	var cfg settings
	if err := s.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("otel: %w", err)
	}
	res, err := newResource()
	if err != nil {
		return nil, fmt.Errorf("otel: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	tp := sdktrace.NewTracerProvider(processor, sdktrace.WithResource(res))
	return &OpenTelemetry{
		tp:             tp,
		tracer:         tp.Tracer(tracerName),
		messageLogging: cfg.MessageLogging == nil || *cfg.MessageLogging,
		logger:         logger.With("callback", Name),
	}, nil
}

// newResource is service.name, deployment.environment and model_id, overridden by
// OTEL_RESOURCE_ATTRIBUTES. Without a name the service is the SDK's unknown_service:<executable>,
// and without a model id the service is.
func newResource() (*resource.Resource, error) {
	service := batch.Env("OTEL_SERVICE_NAME", "litellm")
	base := resource.NewSchemaless(
		attribute.String("service.name", cmp.Or(service, "unknown_service:"+filepath.Base(os.Args[0]))),
		attribute.String("deployment.environment", batch.Env("OTEL_ENVIRONMENT_NAME", "production")),
		attribute.String("model_id", cmp.Or(batch.Env("OTEL_MODEL_ID", service), service)),
	)
	env, err := resource.New(context.Background(), resource.WithFromEnv())
	if err != nil {
		return nil, err
	}
	return resource.Merge(base, env)
}

// exporterName is the exporter to use: the one named, except that an endpoint with console sends
// OTLP/HTTP (LiteLLM's OpenTelemetryConfig infers otlp_http).
func exporterName(exporter, endpoint string) string {
	if exporter == "console" && endpoint != "" {
		return "otlp_http"
	}
	return exporter
}

// The collectors the OTLP exporters send to without an endpoint: opentelemetry-python's defaults,
// which do not use TLS as Go's do.
const (
	defaultHTTPEndpoint = "http://localhost:4318/v1/traces"
	defaultGRPCEndpoint = "http://localhost:4317"
)

// exporterFromEnv is the exporter the environment names; any name but the OTLP ones, an empty one
// among them, prints the spans.
func exporterFromEnv(ctx context.Context) (sdktrace.SpanExporter, error) {
	endpoint := batch.Env("OTEL_EXPORTER_OTLP_ENDPOINT", os.Getenv("OTEL_ENDPOINT"))
	exporter := exporterName(batch.Env("OTEL_EXPORTER_OTLP_PROTOCOL", batch.Env("OTEL_EXPORTER", "console")), endpoint)
	headers := Headers(batch.Env("OTEL_EXPORTER_OTLP_HEADERS", os.Getenv("OTEL_HEADERS")))
	switch exporter {
	case "otlp_http", "http/protobuf", "http/json":
		opts := []otlptracehttp.Option{otlptracehttp.WithHeaders(headers)}
		switch {
		case endpoint != "":
			opts = append(opts, otlptracehttp.WithEndpointURL(TracesEndpoint(endpoint)))
		case os.Getenv(tracesEndpointEnv) == "":
			opts = append(opts, otlptracehttp.WithEndpointURL(defaultHTTPEndpoint))
		}
		return otlptracehttp.New(ctx, opts...)
	case "otlp_grpc", "grpc":
		opts := []otlptracegrpc.Option{otlptracegrpc.WithHeaders(headers)}
		switch {
		case endpoint != "":
			opts = append(opts, otlptracegrpc.WithEndpointURL(endpoint))
		case os.Getenv(tracesEndpointEnv) == "":
			// opentelemetry-python's gRPC exporter takes an empty OTEL_EXPORTER_OTLP_ENDPOINT as the
			// collector's address: every export fails
			opts = append(opts, grpcEndpoint(batch.Env("OTEL_EXPORTER_OTLP_ENDPOINT", defaultGRPCEndpoint)))
		}
		return otlptracegrpc.New(ctx, opts...)
	default:
		return stdouttrace.New()
	}
}

func grpcEndpoint(endpoint string) otlptracegrpc.Option {
	if endpoint == "" {
		return otlptracegrpc.WithEndpoint("")
	}
	return otlptracegrpc.WithEndpointURL(endpoint)
}

// tracesEndpointEnv is the endpoint the OpenTelemetry SDKs read themselves when they are given none.
const tracesEndpointEnv = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"

// TracesEndpoint points an OTLP/HTTP endpoint at /v1/traces (LiteLLM's _normalize_otel_endpoint).
func TracesEndpoint(endpoint string) string {
	endpoint = strings.TrimRight(endpoint, "/")
	switch {
	case strings.Contains(endpoint, "/v2/trace/otlp"), strings.HasSuffix(endpoint, "/v1/traces"):
		return endpoint
	case strings.HasSuffix(endpoint, "/v1/logs"), strings.HasSuffix(endpoint, "/v1/metrics"):
		return endpoint[:strings.LastIndex(endpoint, "/")] + "/traces"
	case strings.HasSuffix(endpoint, "/v1"):
		return endpoint + "/traces"
	default:
		return endpoint + "/v1/traces"
	}
}

// Headers parses "k=v,k2=v2".
func Headers(s string) map[string]string {
	h := map[string]string{}
	for part := range strings.SplitSeq(s, ",") {
		if k, v, ok := strings.Cut(part, "="); ok {
			h[k] = v
		}
	}
	return h
}

// LogSuccessEvent records the span of a successful call.
func (l *OpenTelemetry) LogSuccessEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.record(ctx, ev, false)
}

// LogFailureEvent records the span of a failed call.
func (l *OpenTelemetry) LogFailureEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.record(ctx, ev, true)
}

// Close exports the spans not yet exported and shuts the exporter down.
func (l *OpenTelemetry) Close(ctx context.Context) error {
	return l.tp.Shutdown(ctx)
}

func epoch(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(math.Round(frac*1e9)))
}

func (l *OpenTelemetry) record(ctx context.Context, ev *callback.LogEvent, failed bool) error {
	p := ev.Payload
	if p == nil {
		return fmt.Errorf("otel: standard logging payload missing")
	}
	start, end := ev.StartTime, ev.EndTime
	if p.StartTime > 0 {
		start = epoch(p.StartTime)
	}
	if p.EndTime > 0 {
		end = epoch(p.EndTime)
	}
	ctx = context.WithoutCancel(ctx)
	if ev.Request != nil {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(ev.Request.Headers))
	}
	ctx, span := l.tracer.Start(ctx, SpanName, trace.WithTimestamp(start))
	span.SetAttributes(l.attributes(p, ev.Request)...)
	l.guardrailSpans(ctx, p.GuardrailInfo)
	if failed {
		attrs, msg := errorAttributes(p)
		span.SetAttributes(attrs...)
		span.SetStatus(codes.Error, msg)
	} else {
		span.SetStatus(codes.Ok, "")
	}
	span.End(trace.WithTimestamp(end))
	return nil
}

// guardrailSpans records each guardrail run as a `guardrail` span under ctx's span.
func (l *OpenTelemetry) guardrailSpans(ctx context.Context, infos []hook.GuardrailInformation) {
	for _, g := range infos {
		_, span := l.tracer.Start(ctx, "guardrail", trace.WithTimestamp(epoch(g.StartTime)))
		var a []attribute.KeyValue
		set(&a, "openinference.span.kind", "GUARDRAIL")
		set(&a, "guardrail_name", g.GuardrailName)
		set(&a, "guardrail_mode", g.GuardrailMode)
		set(&a, "guardrail_status", string(g.GuardrailStatus))
		if g.MaskedEntityCount != nil {
			set(&a, "masked_entity_count", g.MaskedEntityCount)
		}
		set(&a, "guardrail_response", g.GuardrailResponse)
		span.SetAttributes(a...)
		span.End(trace.WithTimestamp(epoch(g.EndTime)))
	}
}

// value converts a JSON value to an attribute value: scalars as they are, anything else as JSON.
func value(v any) (attribute.Value, bool) {
	switch v := v.(type) {
	case nil:
		return attribute.Value{}, false
	case string:
		return attribute.StringValue(v), true
	case bool:
		return attribute.BoolValue(v), true
	case int:
		return attribute.IntValue(v), true
	case int64:
		return attribute.Int64Value(v), true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return attribute.Int64Value(int64(v)), true
		}
		return attribute.Float64Value(v), true
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return attribute.Int64Value(i), true
		}
		if f, err := v.Float64(); err == nil {
			return attribute.Float64Value(f), true
		}
		return attribute.StringValue(v.String()), true
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return attribute.StringValue(fmt.Sprint(v)), true
		}
		return attribute.StringValue(string(b)), true
	}
}

func set(out *[]attribute.KeyValue, key string, v any) {
	if val, ok := value(v); ok {
		*out = append(*out, attribute.KeyValue{Key: attribute.Key(key), Value: val})
	}
}

func asMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func (l *OpenTelemetry) attributes(p *callback.StandardLoggingPayload, req *hook.Request) []attribute.KeyValue {
	var a []attribute.KeyValue
	if u, err := url.Parse(p.APIBase); err == nil && u.Hostname() != "" {
		set(&a, "server.address", u.Hostname())
		if port, err := strconv.Atoi(u.Port()); err == nil {
			set(&a, "server.port", port)
		}
	}
	for k, v := range asMap(p.Metadata) {
		set(&a, "metadata."+k, v)
	}
	set(&a, "hidden_params", p.HiddenParams)
	set(&a, "gen_ai.request.model", p.Model)
	set(&a, "llm.request.type", p.CallType)
	set(&a, "gen_ai.system", cmp.Or(string(p.CustomLLMProvider), "Unknown"))
	params := p.ModelParameters
	for _, k := range []string{"max_tokens", "temperature", "top_p"} {
		if v := params[k]; truthy(v) {
			set(&a, "gen_ai.request."+k, v)
		}
	}
	// Python's str(bool)
	streaming := "False"
	if p.Stream {
		streaming = "True"
	}
	set(&a, "llm.is_streaming", streaming)
	if u, ok := params["user"].(string); ok && u != "" {
		set(&a, "llm.user", u)
	}
	resp, _ := p.Response.(map[string]any)
	set(&a, "gen_ai.response.id", cmp.Or(str(resp["id"]), p.ID))
	set(&a, "litellm.call_id", string(p.LiteLLMCallID))
	set(&a, "gen_ai.response.model", cmp.Or(str(resp["model"]), p.ModelGroup))
	if p.TotalTokens > 0 || p.PromptTokens > 0 || p.CompletionTokens > 0 {
		set(&a, "gen_ai.usage.total_tokens", p.TotalTokens)
		set(&a, "gen_ai.usage.output_tokens", p.CompletionTokens)
		set(&a, "gen_ai.usage.input_tokens", p.PromptTokens)
	}
	if reasons := finishReasons(resp); len(reasons) > 0 {
		set(&a, "gen_ai.response.finish_reasons", reasons)
	}
	if l.messageLogging {
		for i, f := range functions(params["tools"]) {
			prefix := "llm.request.functions." + strconv.Itoa(i)
			set(&a, prefix+".name", f.name)
			set(&a, prefix+".description", f.description)
			set(&a, prefix+".parameters", f.parameters)
		}
		for i, c := range toolCalls(resp) {
			prefix := "gen_ai.completion." + strconv.Itoa(i) + ".function_call"
			set(&a, prefix+".name", c.name)
			set(&a, prefix+".arguments", c.arguments)
		}
		if msgs := inputMessages(p.Messages); len(msgs) > 0 {
			set(&a, "gen_ai.input.messages", msgs)
		}
		if s, ok := systemPrompt(params, req).(string); ok && s != "" {
			set(&a, "gen_ai.system_instructions", s)
		} else if blocks, ok := systemPrompt(params, req).([]any); ok && len(blocks) > 0 {
			set(&a, "gen_ai.system_instructions", []map[string]any{{"role": "system", "parts": parts(blocks)}})
		}
		if out := outputMessages(resp); len(out) > 0 {
			set(&a, "gen_ai.output.messages", out)
		}
	}
	set(&a, "gen_ai.operation.name", cmp.Or(p.CallType, "chat"))
	return a
}

// systemPrompt is the request's system prompt: the Responses API's instructions or the Messages
// API's system (a string or text blocks).
func systemPrompt(params map[string]any, req *hook.Request) any {
	if v := params["instructions"]; v != nil {
		return v
	}
	if req == nil {
		return nil
	}
	if v := req.Body["instructions"]; v != nil {
		return v
	}
	return req.Body["system"]
}

// truthy is Python's truthiness of a JSON scalar (LiteLLM sets these attributes only when truthy).
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	case float64:
		return v != 0
	case string:
		return v != ""
	case bool:
		return v
	}
	return true
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

type part = map[string]any

// parts turns message content into OTel GenAI parts: text as {type: text, content}, any other
// block as it is.
func parts(content any) []part {
	switch c := content.(type) {
	case string:
		return []part{{"type": "text", "content": c}}
	case []any:
		out := make([]part, 0, len(c))
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := m["text"].(string); ok {
				out = append(out, part{"type": "text", "content": text})
			} else {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// inputMessages are the request's messages (or Responses input) in the OTel GenAI format.
func inputMessages(v any) []map[string]any {
	if s, ok := v.(string); ok {
		return []map[string]any{{"role": "user", "parts": parts(s)}}
	}
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]any{"role": cmp.Or(str(m["role"]), "user"), "parts": parts(m["content"])})
	}
	return out
}

// outputMessages are the response's messages: the message items of a Responses output, or the
// content of an Anthropic message.
func outputMessages(resp map[string]any) []map[string]any {
	if resp == nil {
		return nil
	}
	if output, ok := resp["output"].([]any); ok {
		var out []map[string]any
		for _, item := range output {
			m, ok := item.(map[string]any)
			if !ok || m["type"] != "message" {
				continue
			}
			out = append(out, map[string]any{"role": cmp.Or(str(m["role"]), "assistant"), "parts": parts(m["content"])})
		}
		return out
	}
	if content, ok := resp["content"].([]any); ok {
		msg := map[string]any{"role": cmp.Or(str(resp["role"]), "assistant"), "parts": parts(content)}
		if r := str(resp["stop_reason"]); r != "" {
			msg["finish_reason"] = r
		}
		return []map[string]any{msg}
	}
	return nil
}

// finishReasons are why the response ended: a Responses API status or an Anthropic stop_reason.
func finishReasons(resp map[string]any) []string {
	if r := cmp.Or(str(resp["status"]), str(resp["stop_reason"])); r != "" {
		return []string{r}
	}
	return nil
}

type function struct {
	name, description string
	parameters        any
}

// functions are the function tools of a request, in the Responses API's, the Chat Completions
// API's or the Messages API's shape.
func functions(tools any) []function {
	items, _ := tools.([]any)
	var out []function
	for _, item := range items {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fn, ok := t["function"].(map[string]any); ok {
			t = fn
		}
		name := str(t["name"])
		if name == "" {
			continue
		}
		f := function{name: name, description: str(t["description"]), parameters: t["parameters"]}
		if f.parameters == nil {
			f.parameters = t["input_schema"]
		}
		out = append(out, f)
	}
	return out
}

type toolCall struct{ name, arguments string }

// toolCalls are the function calls of a response: Responses API function_call items or Anthropic
// tool_use blocks (whose input becomes the JSON arguments).
func toolCalls(resp map[string]any) []toolCall {
	var out []toolCall
	if output, ok := resp["output"].([]any); ok {
		for _, item := range output {
			if m, ok := item.(map[string]any); ok && m["type"] == "function_call" {
				out = append(out, toolCall{name: str(m["name"]), arguments: str(m["arguments"])})
			}
		}
		return out
	}
	content, _ := resp["content"].([]any)
	for _, item := range content {
		m, ok := item.(map[string]any)
		if !ok || m["type"] != "tool_use" {
			continue
		}
		args, err := json.Marshal(m["input"])
		if err != nil {
			continue
		}
		out = append(out, toolCall{name: str(m["name"]), arguments: string(args)})
	}
	return out
}

// errorAttributes are the error.* attributes of a failed call, and the status description.
func errorAttributes(p *callback.StandardLoggingPayload) ([]attribute.KeyValue, string) {
	var a []attribute.KeyValue
	info := p.ErrorInformation
	if info == nil {
		if p.ErrorStr != nil && *p.ErrorStr != "" {
			set(&a, "error.message", *p.ErrorStr)
			return a, *p.ErrorStr
		}
		return a, ""
	}
	if info.ErrorCode != "" {
		set(&a, "error.code", info.ErrorCode)
		if code, err := strconv.Atoi(info.ErrorCode); err == nil {
			set(&a, "http.response.status_code", code)
		}
	}
	if info.ErrorClass != "" {
		set(&a, "error.type", info.ErrorClass)
	}
	if info.ErrorMessage != "" {
		set(&a, "error.message", info.ErrorMessage)
	}
	if info.Provider() != "" {
		set(&a, "error.llm_provider", info.Provider())
	}
	if info.Traceback != "" {
		set(&a, "error.stack_trace", info.Traceback)
	}
	return a, cmp.Or(info.ErrorMessage, info.ErrorClass)
}
