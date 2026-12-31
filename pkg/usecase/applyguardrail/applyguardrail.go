// Package applyguardrail is the use case of applying one guardrail to a text, without a model call
// (LiteLLM's POST /guardrails/apply_guardrail).
package applyguardrail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/budget"
)

// Response formats.
const (
	FormatStandard = "standard"
	FormatNative   = "native"
)

// Input is an apply_guardrail request (LiteLLM's ApplyGuardrailRequest) and who sent it.
type Input struct {
	GuardrailName string
	Text          string
	Images        []string
	// InputType is "request" or "response"; nil when the request does not say.
	InputType      *string
	Messages       []map[string]any
	Metadata       map[string]any
	ResponseFormat string

	Route       string
	Headers     http.Header
	Host        string
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// Applier applies the configured guardrails.
type Applier struct {
	guardrails map[string]guardrail.Guardrail
	// loggingOnly are those that check what is logged, in config order
	loggingOnly []guardrail.Guardrail
	callbacks   *callback.Manager
	prices      *cost.Map
	spend       *spend.Tracker
	scopes      spend.Headers
	blocked     blockedtext.Store
}

// Option configures an Applier.
type Option func(*Applier)

// WithSpend counts what each call's guardrail cost against the scopes of its key and those its headers
// name, and refuses a call whose scope spent its budget, with tracker (see proxy.WithSpend).
func WithSpend(tracker *spend.Tracker, headers spend.Headers) Option {
	return func(s *Applier) { s.spend, s.scopes = tracker, headers }
}

// WithBlockedTexts stores the texts the guardrails refuse, which are in no log, with w.
func WithBlockedTexts(w blockedtext.Store) Option { return func(s *Applier) { s.blocked = w } }

// New returns an Applier of the guardrails; each call is logged to callbacks, with what its
// guardrail cost at prices (nil: calls are not priced).
func New(gs []guardrail.Guardrail, callbacks *callback.Manager, prices *cost.Map, opts ...Option) *Applier {
	s := &Applier{guardrails: map[string]guardrail.Guardrail{}, callbacks: callbacks, prices: prices}
	for _, g := range gs {
		s.guardrails[g.Base().Name] = g
		if slices.Contains(g.Base().Mode, guardrail.LoggingOnly) {
			s.loggingOnly = append(s.loggingOnly, g)
		}
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Apply runs the guardrail and returns the response body: {"response_text": ...} in the standard
// format, the guardrail's own findings in the native one. A block is returned as the guardrail's
// error; a bad request as a *hook.HTTPError. A call of an unknown guardrail is not logged.
func (s *Applier) Apply(ctx context.Context, in Input) (any, error) {
	g, found := s.guardrails[in.GuardrailName]
	if !found {
		return nil, &hook.HTTPError{
			StatusCode: http.StatusNotFound,
			Detail:     fmt.Sprintf("Guardrail '%s' not found. Please ensure the guardrail is configured in your LiteLLM proxy.", in.GuardrailName),
		}
	}
	start := time.Now()
	req := &hook.Request{
		CallType:  hook.CallTypePassThrough,
		Route:     in.Route,
		Body:      requestData(in),
		Metadata:  in.Metadata,
		Headers:   in.Headers,
		Host:      in.Host,
		CallID:    ids.UUID(),
		Auth:      in.Auth,
		StartTime: start,
	}
	var body any
	var messages []any
	scopes, err := s.budget(ctx, &in)
	if err == nil {
		var checked string
		body, checked, err = apply(ctx, g, req, &in)
		messages = loggedMessages(&in, checked)
	}
	if req.Block != nil {
		req.Block.Err = err
		if len(req.Block.Texts) == 0 && in.Text != "" {
			// refused for its images
			req.Block.Texts = []string{in.Text}
		}
	}
	end := time.Now()
	// the call has no other guardrail, so LiteLLM's log lists none as applied
	req.AppliedGuardrails = nil
	// the guardrail is done with the messages of the request: from here they are what the log shows
	req.Body = maps.Clone(req.Body)
	delete(req.Body, "messages")
	if messages != nil {
		req.Body["messages"] = messages
	}
	if req.Block != nil {
		refused := *req
		if len(in.Messages) > 0 && len(in.Images) > 0 {
			// the log has no room for them beside the messages
			refused.Body = map[string]any{"messages": slices.Concat(messages, loggedMessages(&Input{Images: in.Images}, in.Text))}
		}
		blockedtext.Keep(s.blocked, &refused, start, *req.Block)
	}
	var logged map[string]any
	if err == nil {
		logged = map[string]any{"response": body}
	}
	paid := guardrail.Price(req.GuardrailInformation, s.prices)
	if s.spend != nil && paid > 0 {
		session := callback.SessionID(req, spend.SessionOf(in.Headers))
		if len(s.loggingOnly) > 0 {
			// they check the call once this is handed on
			session = callback.SafeSessionID(req, session)
		}
		s.spend.Record(spend.Call{ID: req.CallID, At: end, Session: session, Scopes: scopes,
			Record: cost.Record{Guardrails: paid}.Strip()})
	}
	ev := &callback.LogEvent{Request: req, Response: logged, Err: err, StartTime: start, EndTime: end}
	ev.Payload = callback.NewPayload(callback.PayloadInput{
		Request: req, Response: logged, Err: err, StartTime: start, EndTime: end, RequesterIP: in.RequesterIP,
	})
	ev.Payload.HiddenParams.LiteLLMOverheadTimeMs = nil
	ev.Payload.CacheHit = new(false)
	if err == nil {
		ev.Payload.HiddenParams.ResponseCost = nil
	}
	if err == nil && ev.Payload.Metadata.UsageObject == nil {
		ev.Payload.Metadata.UsageObject = map[string]any{}
	}
	ev.Payload.ResponseCost, ev.Payload.CostBreakdown = paid, ev.Payload.CostBreakdown.Guarded(paid)
	if err != nil {
		s.callbacks.LogFailure(ctx, ev)
		return nil, err
	}
	s.callbacks.LogSuccessAfter(ctx, ev, func(ctx context.Context) { s.checkLogged(ctx, ev, body) })
	return body, nil
}

// budget reads the scopes the call counts against, and refuses it when one spent its budget.
func (s *Applier) budget(ctx context.Context, in *Input) ([]spend.Scope, error) {
	if s.spend == nil {
		return nil, nil
	}
	scopes, err := budget.Scopes(s.scopes, in.Headers, in.Auth.KeyMetadata)
	if err != nil {
		return nil, err
	}
	return scopes, budget.Check(ctx, s.spend, scopes)
}

// requestData is what the guardrail sees as the request (LiteLLM's prepare_request_data).
func requestData(in Input) map[string]any {
	data := map[string]any{}
	if in.Messages != nil {
		data["messages"] = in.Messages
	}
	if in.Metadata != nil {
		data["metadata"] = in.Metadata
	}
	return data
}

// loggedMessages are the messages the log shows (LiteLLM's _logged_user_message): those of the request,
// else what it had checked, with its text as the guardrail left it. The messages of a request whose text
// was masked may hold the original, which no log may show: its text stands in their place.
func loggedMessages(in *Input, checked string) []any {
	if len(in.Messages) > 0 && checked == in.Text {
		messages := make([]any, len(in.Messages))
		for i, m := range in.Messages {
			messages[i] = m
		}
		return messages
	}
	if len(in.Images) == 0 {
		return []any{map[string]any{"role": "user", "content": checked}}
	}
	var parts []any
	if checked != "" {
		parts = append(parts, map[string]any{"type": "text", "text": checked})
	}
	for _, image := range in.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": image}})
	}
	return []any{map[string]any{"role": "user", "content": parts}}
}

// apply returns the response body, and the text as the guardrail left it, though the call fails.
func apply(ctx context.Context, g guardrail.Guardrail, req *hook.Request, in *Input) (body any, checked string, err error) {
	checked = in.Text
	inputType := resolveInputType(in, g.Base())
	event := guardrail.PreCall
	if inputType == guardrail.InputResponse {
		event = guardrail.PostCall
	}
	if len(in.Images) > 0 {
		if err := scanImages(ctx, g, req, in, inputType, event); err != nil {
			return nil, checked, anonymous(err)
		}
	}
	var out guardrail.Inputs
	if in.Text != "" || len(in.Messages) > 0 || len(in.Images) == 0 {
		var err error
		if out, err = guardrail.Apply(ctx, g, guardrail.Inputs{Texts: []string{in.Text}}, req, inputType, event); err != nil {
			return nil, checked, anonymous(err)
		}
	}
	if len(out.Texts) > 0 {
		checked = out.Texts[0]
	}
	if in.ResponseFormat == FormatNative {
		findings, err := nativeFindings(req, in.GuardrailName)
		if err != nil {
			return nil, checked, anonymous(err)
		}
		return findings, checked, nil
	}
	return map[string]any{"response_text": checked}, checked, nil
}

// anonymous is err without the guardrail's name and mode in its detail: LiteLLM says them only of the
// guardrails its hooks run.
func anonymous(err error) error {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		return err
	}
	detail, ok := he.Detail.(map[string]any)
	if !ok {
		return err
	}
	out := *he
	detail = maps.Clone(detail)
	delete(detail, "guardrail_name")
	delete(detail, "guardrail_mode")
	out.Detail = detail
	return &out
}

// scanImages has g check the images before the text (LiteLLM's scan_images): a guardrail that cannot
// check them refuses the request, so no image passes unchecked.
func scanImages(ctx context.Context, g guardrail.Guardrail, req *hook.Request, in *Input, inputType guardrail.InputType, event guardrail.EventHook) error {
	scanner, ok := g.(guardrail.ImageScanner)
	if !ok {
		return unprocessable(fmt.Sprintf("Guardrail '%s' does not support image scanning.", in.GuardrailName))
	}
	if len(in.Messages) > 0 && in.Text == "" {
		return unprocessable(fmt.Sprintf("Guardrail '%s' scans 'text' and ignores 'messages', so put the text to scan in 'text'.", in.GuardrailName))
	}
	err := guardrail.ScanImages(ctx, scanner, in.Images, req, inputType, event)
	if notScanned, ok := errors.AsType[*guardrail.ImageNotScannedError](err); ok {
		// LiteLLM logs the calls of the provider alone
		req.GuardrailInformation = slices.DeleteFunc(req.GuardrailInformation, func(info hook.GuardrailInformation) bool {
			return info.GuardrailStatus == hook.GuardrailNotRun
		})
		if len(req.GuardrailInformation) == 0 {
			req.GuardrailInformation = nil
		}
		return unprocessable(notScanned.Detail)
	}
	return err
}

// resolveInputType is LiteLLM's: a request checked by a post_call guardrail is checked as a response.
// The native format honours an input_type the client set.
// A mode written as a list is none of post_call, though it have no other.
func resolveInputType(in *Input, base *guardrail.Base) guardrail.InputType {
	if in.ResponseFormat == FormatNative && in.InputType != nil {
		if *in.InputType == string(guardrail.InputResponse) {
			return guardrail.InputResponse
		}
		return guardrail.InputRequest
	}
	requested := string(guardrail.InputRequest)
	if in.InputType != nil {
		requested = *in.InputType
	}
	if requested == string(guardrail.InputResponse) || !base.ModeList && slices.Equal(base.Mode, guardrail.Mode{guardrail.PostCall}) {
		return guardrail.InputResponse
	}
	return guardrail.InputRequest
}

// nativeFindings are the structured findings the guardrail recorded (e.g. Bedrock's response).
func nativeFindings(req *hook.Request, name string) (any, error) {
	var findings []any
	for _, info := range req.GuardrailInformation {
		if info.GuardrailName != name {
			continue
		}
		b, err := json.Marshal(info.GuardrailResponse)
		if err != nil {
			continue
		}
		if b = bytes.TrimSpace(b); len(b) > 0 && (b[0] == '{' || b[0] == '[') {
			findings = append(findings, json.RawMessage(b))
		}
	}
	switch len(findings) {
	case 0:
		return nil, unprocessable(fmt.Sprintf("Guardrail '%s' did not report structured native findings.", name))
	case 1:
		return findings[0], nil
	default:
		return findings, nil
	}
}

func unprocessable(msg string) error {
	return &hook.HTTPError{StatusCode: http.StatusUnprocessableEntity, Detail: msg, Class: hook.ClassHTTPException}
}
