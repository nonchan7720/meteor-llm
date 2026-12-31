package guardrail

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Apply runs g.ApplyGuardrail and records the run on req (LiteLLM's log_guardrail_information): the
// status, the provider's findings or whether it allowed or masked, and that the guardrail was applied. The record never holds what was checked: not the inputs, and not the spans a finding
// matched (see Redact), since it ends up in the logs of every callback.
func Apply(ctx context.Context, g Guardrail, inputs Inputs, req *hook.Request, inputType InputType, event EventHook) (Inputs, error) {
	var out Inputs
	err := record(ctx, g, req, inputType, event, func(ctx context.Context) (string, error) {
		var err error
		out, err = g.ApplyGuardrail(ctx, inputs, req, inputType)
		if slices.Equal(out.Texts, inputs.Texts) {
			return "allow", err
		}
		return "mask", err
	})
	refused(req, g, event, inputType, inputs, err)
	return out, err
}

// refused records on req that g refused inputs, when err says so.
func refused(req *hook.Request, g Guardrail, event EventHook, inputType InputType, inputs Inputs, err error) {
	if IsBlock(err) {
		Refuse(req, g, event, inputType, inputs, err)
	}
}

// Refuse records on req that inputs were refused with err for the sake of g. What a logging_only guardrail
// refuses goes on, but for its log.
func Refuse(req *hook.Request, g Guardrail, event EventHook, inputType InputType, inputs Inputs, err error) {
	if req == nil {
		return
	}
	texts := slices.Clone(inputs.Texts)
	if len(inputs.Attachments) > 0 {
		known := map[string]bool{"": true}
		for _, text := range texts {
			known[text] = true
		}
		for _, a := range inputs.Attachments {
			if !known[a.Text] {
				known[a.Text] = true
				texts = append(texts, a.Text)
			}
		}
	}
	b := hook.Block{GuardrailName: g.Base().Name, Mode: string(event), Answer: inputType == InputResponse, Texts: texts}
	if event == LoggingOnly {
		req.RefuseLog(b)
		return
	}
	b.Err = err
	req.Refuse(b)
}

// ScanImages runs s.ScanImages and records the run on req as Apply does. An image the guardrail
// could not check is recorded as not run.
func ScanImages(ctx context.Context, s ImageScanner, images []string, req *hook.Request, inputType InputType, event EventHook) error {
	err := record(ctx, s, req, inputType, event, func(ctx context.Context) (string, error) {
		return "allow", s.ScanImages(ctx, images, req, inputType)
	})
	refused(req, s, event, inputType, Inputs{}, err)
	return err
}

// record runs check, which returns its verdict when it passes, and records the run on req: an entry
// for each of the findings the guardrail recorded (see Record), else one for the run. Its error says
// which guardrail raised it, as LiteLLM's enrich_http_exception_with_guardrail_context has it say.
func record(ctx context.Context, g Guardrail, req *hook.Request, inputType InputType, event EventHook, check func(context.Context) (string, error)) error {
	start := time.Now()
	native := &recorder{}
	ctx = context.WithValue(ctx, recorderKey{}, native)
	var verdict string
	var err error
	if event == LoggingOnly {
		verdict, err = survive(ctx, check)
	} else {
		verdict, err = check(ctx)
	}
	end := time.Now()

	base := g.Base()
	status, summary := outcome(verdict, err)
	findings, mode := native.findings, event
	var provider *string
	if len(findings) > 0 && base.Provider != "" {
		provider = &base.Provider
	}
	switch {
	case len(findings) == 0:
		findings = []Finding{{Response: summary, Start: start, end: end}}
	case event == LoggingOnly && inputType == InputRequest:
		// the provider's findings are logged as those of the event that checks the same
		mode = PreCall
	case event == LoggingOnly:
		mode = PostCall
	}
	if req != nil {
		for _, f := range findings {
			if f.Start.IsZero() {
				f.Start = start
			}
			req.Masked = append(req.Masked, masked(f.Response)...)
			req.GuardrailInformation = append(req.GuardrailInformation, hook.GuardrailInformation{
				GuardrailName:     base.Name,
				GuardrailProvider: provider,
				GuardrailMode:     string(mode),
				GuardrailResponse: forLog(f.Response),
				GuardrailStatus:   cmp.Or(f.Status, status),
				StartTime:         epochSeconds(f.Start),
				EndTime:           epochSeconds(f.end),
				Duration:          f.end.Sub(f.Start).Seconds(),
				GuardrailDetail:   f.Detail,
			})
		}
		req.AddAppliedGuardrail(base.Name)
	}
	return named(err, base)
}

// survive is check, whose panic is a failure of its guardrail alone: the call is over, and what the others say of
// its log still counts.
func survive(ctx context.Context, check func(context.Context) (string, error)) (verdict string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the guardrail failed: %w", Panicked(r))
		}
	}()
	return check(ctx)
}

// Panicked is the error of a panic with r, of what reads the texts of a call: it says of r only what cannot quote
// them.
func Panicked(r any) error {
	if err, ok := r.(runtime.Error); ok {
		return fmt.Errorf("panic: %w", err)
	}
	return fmt.Errorf("panic with a %T", r)
}

// Price prices the runs of infos that report the units they are billed by, at m's prices, and returns
// what they cost in all.
func Price(infos []hook.GuardrailInformation, m *cost.Map) float64 {
	if m == nil {
		return 0
	}
	var total float64
	for i := range infos {
		info := &infos[i]
		if info.GuardrailCost == nil && len(info.GuardrailUsage) > 0 {
			byUnit, sum := m.GuardrailCost(info.Region, info.GuardrailUsage)
			info.GuardrailCost, info.GuardrailCostByUnit = &sum, byUnit
		}
		if info.GuardrailCost != nil {
			total += *info.GuardrailCost
		}
	}
	return total
}

// outcome is the status of a run and what the log says of it: its verdict, or why it did not pass.
func outcome(verdict string, err error) (hook.GuardrailStatus, any) {
	var notScanned *ImageNotScannedError
	switch {
	case err == nil:
		return hook.GuardrailSuccess, verdict
	case errors.As(err, &notScanned):
		return hook.GuardrailNotRun, notScanned.Detail
	case IsBlock(err):
		return hook.GuardrailIntervened, errorMessage(err)
	}
	return hook.GuardrailFailedToRespond, err.Error()
}

// named is err, the detail of an HTTPError naming the guardrail and its mode.
func named(err error, base *Base) error {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		return err
	}
	out := *he
	out.Class = cmp.Or(out.Class, hook.ClassHTTPException)
	if detail, ok := he.Detail.(map[string]any); ok {
		detail = maps.Clone(detail)
		if _, ok := detail["guardrail_name"]; !ok {
			detail["guardrail_name"] = base.Name
		}
		if _, ok := detail["guardrail_mode"]; !ok && len(base.Mode) > 0 {
			detail["guardrail_mode"] = base.modeValue()
		}
		out.Detail = detail
	}
	return &out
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

// quotes are the fields of a guardrail's findings that quote what it checked: LiteLLM's match and regex, and
// those in which the findings of Bedrock's automated reasoning tell its statements.
var quotes = map[string]bool{
	"match": true, "regex": true, "naturalLanguage": true, "logic": true,
	"untranslatedPremises": true, "untranslatedClaims": true,
}

// Redact returns a copy of v in which every value of quotes, at any depth, is "[REDACTED]", so what the user
// wrote is never echoed in an error or a log (LiteLLM's redact_nested_match_and_regex_keys). Values other than JSON maps and lists are kept as they are.
func Redact(v any) any {
	switch n := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			if quotes[k] {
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

// masked are the spans that the finding v says were masked, not blocked: the "match" of what has the action
// ANONYMIZED, at any depth.
func masked(v any) []string {
	var out []string
	switch n := v.(type) {
	case map[string]any:
		if match, ok := n["match"].(string); ok && match != "" && n["action"] == "ANONYMIZED" {
			out = append(out, match)
		}
		for _, child := range n {
			out = append(out, masked(child)...)
		}
	case []any:
		for _, child := range n {
			out = append(out, masked(child)...)
		}
	}
	return out
}

type recorderKey struct{}

type recorder struct{ findings []Finding }

// Finding is what a guardrail found in one call of its provider: an entry of guardrail_information.
type Finding struct {
	// Response is the provider's response.
	Response any
	// Status is the outcome of the call; empty for the outcome of the run.
	Status hook.GuardrailStatus
	// Start is when the call started; the zero time for the start of the run.
	Start  time.Time
	Detail hook.GuardrailDetail
	end    time.Time
}

// Record records f, which ended now, as a finding of this run. It does nothing outside Apply and
// ScanImages.
func Record(ctx context.Context, f Finding) {
	if r, ok := ctx.Value(recorderKey{}).(*recorder); ok {
		f.end = time.Now()
		r.findings = append(r.findings, f)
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
