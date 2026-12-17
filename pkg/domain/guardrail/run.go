package guardrail

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Apply runs g.ApplyGuardrail and records the run on req (LiteLLM's log_guardrail_information): the
// status, whether it allowed or masked, the error message on a block, and that the guardrail was
// applied. The record never holds what was checked: not the inputs, and not the spans a finding
// matched (see Redact), since it ends up in the logs of every callback.
func Apply(ctx context.Context, g Guardrail, inputs Inputs, req *hook.Request, inputType InputType, event EventHook) (Inputs, error) {
	var out Inputs
	err := record(ctx, g, req, event, func(ctx context.Context) (string, error) {
		var err error
		out, err = g.ApplyGuardrail(ctx, inputs, req, inputType)
		if slices.Equal(out.Texts, inputs.Texts) {
			return "allow", err
		}
		return "mask", err
	})
	return out, err
}

// ScanImages runs s.ScanImages and records the run on req as Apply does. An image the guardrail
// could not check is recorded as not run.
func ScanImages(ctx context.Context, s ImageScanner, images []string, req *hook.Request, inputType InputType, event EventHook) error {
	return record(ctx, s, req, event, func(ctx context.Context) (string, error) {
		return "allow", s.ScanImages(ctx, images, req, inputType)
	})
}

// record runs check, which returns its verdict when it passes, and records the run on req.
func record(ctx context.Context, g Guardrail, req *hook.Request, event EventHook, check func(context.Context) (string, error)) error {
	start := time.Now()
	native := &nativeRecorder{}
	verdict, err := check(context.WithValue(ctx, nativeKey{}, native))
	end := time.Now()

	base := g.Base()
	info := hook.GuardrailInformation{
		GuardrailName:     base.Name,
		GuardrailProvider: base.Provider,
		GuardrailMode:     string(event),
		StartTime:         epochSeconds(start),
		EndTime:           epochSeconds(end),
		Duration:          end.Sub(start).Seconds(),
	}
	var notScanned *ImageNotScannedError
	switch {
	case err == nil:
		info.GuardrailStatus = hook.GuardrailSuccess
		info.GuardrailResponse = verdict
	case errors.As(err, &notScanned):
		info.GuardrailStatus = hook.GuardrailNotRun
		info.GuardrailResponse = notScanned.Detail
	case IsBlock(err):
		info.GuardrailStatus = hook.GuardrailIntervened
		info.GuardrailResponse = errorMessage(err)
	default:
		info.GuardrailStatus = hook.GuardrailFailedToRespond
		info.GuardrailResponse = err.Error()
	}
	if native.set {
		// the guardrail's own findings (e.g. the Bedrock response) replace the summary
		info.GuardrailResponse = forLog(native.value)
	}
	if req != nil {
		req.GuardrailInformation = append(req.GuardrailInformation, info)
		req.AddAppliedGuardrail(base.Name)
	}
	return err
}

// forLog is v as a log may hold it: a copy without the request's secret_fields and with every
// matched span redacted.
func forLog(v any) any {
	v = Redact(v)
	switch n := v.(type) {
	case map[string]any:
		delete(n, "secret_fields")
	case []any:
		for _, item := range n {
			if m, ok := item.(map[string]any); ok {
				delete(m, "secret_fields")
			}
		}
	}
	return v
}

// Redact returns a copy of v in which every "match" and "regex" value, at any depth, is
// "[REDACTED]", so what the user wrote is never echoed in an error or a log (LiteLLM's
// redact_nested_match_and_regex_keys). Values other than JSON maps and lists are kept as they are.
func Redact(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			if k == "match" || k == "regex" {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = Redact(child)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = Redact(child)
		}
		return out
	case []map[string]any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = Redact(child)
		}
		return out
	}
	return v
}

type nativeKey struct{}

type nativeRecorder struct {
	set   bool
	value any
}

// RecordNativeResponse records the guardrail's own findings (e.g. the provider's response) as the
// guardrail_response of this run. It does nothing outside Apply.
func RecordNativeResponse(ctx context.Context, v any) {
	if r, ok := ctx.Value(nativeKey{}).(*nativeRecorder); ok {
		r.set = true
		r.value = v
	}
}

// IsBlock reports whether err is a guardrail's verdict (a block), not a failure to check.
func IsBlock(err error) bool {
	var httpErr *hook.HTTPError
	var raised *hook.GuardrailRaisedError
	var modify *hook.ModifyResponseError
	return errors.As(err, &httpErr) || errors.As(err, &raised) || errors.As(err, &modify)
}

func errorMessage(err error) string {
	if httpErr, ok := errors.AsType[*hook.HTTPError](err); ok {
		msg, _ := httpErr.MessageAndFields()
		return msg
	}
	if modify, ok := errors.AsType[*hook.ModifyResponseError](err); ok {
		return modify.Message
	}
	return err.Error()
}

func epochSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / float64(time.Second)
}

// Params are the litellm_params of a guardrail entry in the config, minus the shared ones.
type Params map[string]any

// Decode decodes the params into out (a struct with json tags).
func (p Params) Decode(out any) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// Factory builds a guardrail from its shared configuration and its own params.
type Factory func(base Base, params Params) (Guardrail, error)
