package otel

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
)

// fill sets every string of v, at any depth, to s, so that a field added later is covered too.
func fill(v reflect.Value, s string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), s)
	case reflect.Struct:
		for _, field := range v.Fields() {
			if field.CanSet() {
				fill(field, s)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), s)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		value := reflect.New(v.Type().Elem()).Elem()
		fill(value, s)
		v.SetMapIndex(reflect.ValueOf("field").Convert(v.Type().Key()), value)
	case reflect.Interface:
		v.Set(reflect.ValueOf(map[string]any{"text": s, "content": []any{s}}))
	case reflect.Int:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	default:
	}
}

// filled is the log of a failed call that says s wherever a client, a model or a provider writes.
func filled(s string) *callback.LogEvent {
	p := &callback.StandardLoggingPayload{}
	fill(reflect.ValueOf(p).Elem(), s)
	p.APIBase = "https://api.example.com/v1/" + s
	p.Messages = []any{map[string]any{"role": s, "content": s}, map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": s}, map[string]any{"type": s, "data": s}}}}
	p.ModelParameters = map[string]any{"user": s, "instructions": s, "max_tokens": s, "temperature": json.Number("0.5"), "top_p": s,
		"tools": []any{map[string]any{"name": s, "description": s, "parameters": map[string]any{s: s}}}}
	p.Response = map[string]any{"id": s, "model": s, "status": s, "output": []any{
		map[string]any{"type": "message", "role": s, "content": []any{map[string]any{"type": "output_text", "text": s}}},
		map[string]any{"type": "reasoning", "summary": []any{map[string]any{"text": s}}},
		map[string]any{"type": "function_call", "name": s, "arguments": s},
	}}
	return &callback.LogEvent{Payload: p, Request: &hook.Request{Headers: http.Header{
		"Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}, "Tracestate": {"vendor=" + strings.ReplaceAll(s, " ", "_")}}}}
}

// printed is what the console exporter prints of ev, and its spans.
func printed(t *testing.T, ev *callback.LogEvent) (string, []map[string]any) {
	t.Helper()
	var out bytes.Buffer
	exp, err := Console{Seal: logseal.New("k").Seal, KnownModel: func(name string) bool { return name == "gpt-4o" }}.exporter(&out)
	if err != nil {
		t.Fatal(err)
	}
	l, err := newLogger(nil, sdktrace.WithSyncer(exp), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.LogFailureEvent(t.Context(), ev); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var spans []map[string]any
	for line := range strings.Lines(out.String()) {
		var span map[string]any
		if err := json.Unmarshal([]byte(line), &span); err != nil {
			t.Fatal(err)
		}
		spans = append(spans, span)
	}
	return out.String(), spans
}

func printedAttributes(span map[string]any) map[string]any {
	out := map[string]any{}
	list, _ := span["Attributes"].([]any)
	for _, a := range list {
		m, _ := a.(map[string]any)
		maps.Copy(out, m)
	}
	return out
}

// The console prints no text of a call: only names, ids and counts, and only where they are one.
func TestConsoleIsEncrypted(t *testing.T) {
	t.Parallel()
	const text = "MARKER the secret plan"
	ev := filled(text)
	ev.Payload.GuardrailInfo[0].GuardrailName, ev.Payload.GuardrailInfo[0].GuardrailMode = "my guard", "pre_call"
	ev.Payload.HiddenParams.ModelID = "my deployment"
	out, spans := printed(t, ev)
	if strings.Contains(out, "MARKER") {
		t.Errorf("printed: %s", out)
	}
	if len(spans) != 2 {
		t.Fatalf("%d spans", len(spans))
	}
	if a := printedAttributes(spans[0]); a["guardrail_name"] != "my guard" || a["guardrail_mode"] != "pre_call" {
		t.Errorf("guardrail span %v", a)
	}

	// what is encrypted is all there for who has the key
	o, err := logseal.NewOpener("k")
	if err != nil {
		t.Fatal(err)
	}
	var opened bytes.Buffer
	if left, err := o.Lines(&opened, strings.NewReader(out)); left > 0 || err != nil {
		t.Errorf("%d values not opened, %v", left, err)
	}
	var span map[string]any
	last := slices.Collect(strings.Lines(opened.String()))[1]
	if err := json.Unmarshal([]byte(last), &span); err != nil {
		t.Fatalf("%v: %s", err, last)
	}
	a := printedAttributes(span)
	if a["error.message"] != text || a["gen_ai.system_instructions"] != text || a["tracestate"] != "vendor=MARKER_the_secret_plan" ||
		!strings.Contains(a["gen_ai.output.messages"].(string), text) || span["Status"].(map[string]any)["Description"] != text { //nolint:errcheck,forcetypeassert // a failure either way
		t.Errorf("decrypted: %v", span)
	}
}

// A single word, which a key or a text in base64 is too, is printed only where a name of the config, of the
// code or of a virtual key's admin stands: not where the client or the provider chose it.
func TestConsolePlainAttributes(t *testing.T) {
	t.Parallel()
	const word = "MARKER"
	_, spans := printed(t, filled(word))
	found := []string{}
	for _, span := range spans {
		for key, v := range printedAttributes(span) {
			if s, ok := v.(string); ok && strings.Contains(s, word) {
				found = append(found, key)
			}
		}
		delete(span, "Attributes")
		if rest, _ := json.Marshal(span); strings.Contains(string(rest), word) {
			t.Errorf("printed beside the attributes: %s", rest)
		}
	}
	slices.Sort(found)
	want := []string{"error.llm_provider", "gen_ai.operation.name", "gen_ai.system", "guardrail_mode", "guardrail_name",
		"guardrail_status", "hidden_params", "llm.request.type",
		"metadata.user_api_key_alias", "metadata.user_api_key_hash", "metadata.user_api_key_team_id", "metadata.user_api_key_user_id"}
	if !slices.Equal(found, want) {
		t.Errorf("in plain %q\nwant     %q", found, want)
	}
}

// What the provider chooses of an answer is printed only as what it is to be.
func TestConsoleOfTheProvider(t *testing.T) {
	t.Parallel()
	const sealed = "enc:v1:"
	for _, c := range []struct {
		key, field, value string
		plain             bool
	}{
		{"gen_ai.response.id", "id", "resp_67ccd2bed1ec8190b14f964abc0542670bb6a6b452d3795b", true},
		{"gen_ai.response.id", "id", "msg_01XFDUDYJgAACzvnptvVoYEL", true},
		{"gen_ai.response.id", "id", "chatcmpl-0af76519-16cd-43dd-8448-eb211c80319c", true},
		{"gen_ai.response.id", "id", "resp_VGhlIHNlY3JldCBwbGFu", false},
		{"gen_ai.response.id", "id", "msg_the-secret-plan", false},
		{"gen_ai.response.model", "model", "gpt-4o", true},
		{"gen_ai.response.model", "model", "sk-1234567890abcdef", false},
		{"gen_ai.response.finish_reasons", "status", "completed", true},
		{"gen_ai.response.finish_reasons", "status", "VGhlIHNlY3JldCBwbGFu", false},
	} {
		ev := filled("MARKER")
		ev.Payload.Response = map[string]any{c.field: c.value}
		_, spans := printed(t, ev)
		got := str(printedAttributes(spans[1])[c.key])
		if c.plain != strings.Contains(got, c.value) || !c.plain && !strings.HasPrefix(got, sealed) {
			t.Errorf("%s %q is printed as %q", c.key, c.value, got)
		}
	}
}

func TestConsoleKeepsCounts(t *testing.T) {
	t.Parallel()
	ev := filled("MARKER")
	p := ev.Payload
	p.LiteLLMCallID, p.ErrorInformation.ErrorCode, p.Model = "0af76519-16cd-43dd-8448-eb211c80319c", "429", "gpt-4o"
	p.ErrorInformation.ErrorClass = "RateLimitError"
	p.Metadata.UsageObject = map[string]any{"prompt_tokens": 3, "total_tokens": "MARKER", "service_tier": "MARKER", "MARKER": 1,
		"prompt_tokens_details": map[string]any{"cached_tokens": 1, "text_tokens": nil, "MARKER": map[string]any{"x": 2}}}
	out, spans := printed(t, ev)
	a := printedAttributes(spans[1])
	for key, want := range map[string]any{"litellm.call_id": "0af76519-16cd-43dd-8448-eb211c80319c", "error.code": "429", "error.type": "RateLimitError", "gen_ai.request.model": "gpt-4o",
		"http.response.status_code": 429.0, "server.address": "api.example.com", "gen_ai.usage.total_tokens": 7.0, "gen_ai.request.temperature": 0.5} {
		if a[key] != want {
			t.Errorf("%s: %v, want %v", key, a[key], want)
		}
	}
	var usage, hidden map[string]any
	_ = json.Unmarshal([]byte(str(a["metadata.usage_object"])), &usage)
	_ = json.Unmarshal([]byte(str(a["hidden_params"])), &hidden)
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	if len(usage) != 3 || usage["prompt_tokens"] != 3.0 || len(details) != 3 || details["cached_tokens"] != 1.0 ||
		!strings.HasPrefix(str(usage["other"]), "enc:v1:") || !strings.HasPrefix(str(details["other"]), "enc:v1:") {
		t.Errorf("usage %v", usage)
	}
	if hidden["response_cost"] != 7.0 || hidden["model_id"] != "MARKER" || !strings.HasPrefix(str(hidden["cache_key"]), "enc:v1:") ||
		!strings.HasPrefix(str(hidden["litellm_model_name"]), "enc:v1:") {
		t.Errorf("hidden params %v", hidden)
	}
	o, err := logseal.NewOpener("k")
	if err != nil {
		t.Fatal(err)
	}
	var opened bytes.Buffer
	if _, err := o.Lines(&opened, strings.NewReader(out)); err != nil || !strings.Contains(opened.String(), "service_tier") {
		t.Errorf("the rest of the usage is lost: %v %s", err, opened.String())
	}
}
