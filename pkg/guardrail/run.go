package guardrail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/hook"
)

// Apply runs g.ApplyGuardrail and records the run on req (LiteLLM's log_guardrail_information): the
// status, whether it allowed or masked, the error message on a block, and that the guardrail was
// applied.
func Apply(ctx context.Context, g Guardrail, inputs Inputs, req *hook.Request, inputType InputType, event EventHook) (Inputs, error) {
	start := time.Now()
	native := &nativeRecorder{}
	out, err := g.ApplyGuardrail(context.WithValue(ctx, nativeKey{}, native), inputs, req, inputType)
	end := time.Now()

	base := g.Base()
	info := hook.GuardrailInformation{
		GuardrailName:     base.Name,
		GuardrailProvider: base.Provider,
		GuardrailMode:     string(event),
		GuardrailRequest:  inputs,
		StartTime:         epochSeconds(start),
		EndTime:           epochSeconds(end),
		Duration:          end.Sub(start).Seconds(),
	}
	switch {
	case err == nil:
		info.GuardrailStatus = hook.GuardrailSuccess
		if slices.Equal(out.Texts, inputs.Texts) {
			info.GuardrailResponse = "allow"
		} else {
			info.GuardrailResponse = "mask"
		}
	case IsBlock(err):
		info.GuardrailStatus = hook.GuardrailIntervened
		info.GuardrailResponse = errorMessage(err)
	default:
		info.GuardrailStatus = hook.GuardrailFailedToRespond
		info.GuardrailResponse = err.Error()
	}
	if native.set {
		// the guardrail's own findings (e.g. the Bedrock response) replace the summary
		info.GuardrailResponse = native.value
	}
	if req != nil {
		req.GuardrailInformation = append(req.GuardrailInformation, info)
		req.AddAppliedGuardrail(base.Name)
	}
	return out, err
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

// Registry maps the `guardrail` value of a config entry (e.g. "bedrock") to its factory
// (LiteLLM's guardrail_initializer_registry).
type Registry struct {
	mu        sync.RWMutex
	factories map[string]Factory
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{factories: map[string]Factory{}}
}

// Register adds a factory under name, replacing an earlier one.
func (r *Registry) Register(name string, f Factory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.factories[name] = f
}

// Names lists the registered guardrail types.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.factories))
	for n := range r.factories {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// New builds the guardrail of the given type.
func (r *Registry) New(kind string, base Base, params Params) (Guardrail, error) {
	r.mu.RLock()
	f, ok := r.factories[kind]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unsupported guardrail %q (supported: %v)", kind, r.Names())
	}
	return f(base, params)
}
