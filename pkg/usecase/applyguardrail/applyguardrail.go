// Package applyguardrail is the use case of applying one guardrail to a text, without a model call
// (LiteLLM's POST /guardrails/apply_guardrail).
package applyguardrail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// CallType is the call type of an apply_guardrail request in the logging payload.
const CallType hook.CallType = "apply_guardrail"

// Response formats.
const (
	FormatStandard = "standard"
	FormatNative   = "native"
)

// Input is an apply_guardrail request (LiteLLM's ApplyGuardrailRequest) and who sent it.
type Input struct {
	GuardrailName string
	// Text is nil when the request has none.
	Text   *string
	Images []string
	// InputType is "request" or "response"; nil when the request does not say.
	InputType      *string
	Messages       []map[string]any
	Metadata       map[string]any
	ResponseFormat string

	Route       string
	Headers     http.Header
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// Applier applies the configured guardrails.
type Applier struct {
	guardrails map[string]guardrail.Guardrail
	callbacks  *callback.Manager
}

// New returns an Applier of the guardrails; each call is logged to callbacks.
func New(gs []guardrail.Guardrail, callbacks *callback.Manager) *Applier {
	s := &Applier{guardrails: map[string]guardrail.Guardrail{}, callbacks: callbacks}
	for _, g := range gs {
		s.guardrails[g.Base().Name] = g
	}
	return s
}

// Apply runs the guardrail and returns the response body: {"response_text": ...} in the standard
// format, the guardrail's own findings in the native one. A block is returned as the guardrail's
// error; a bad request as a *hook.HTTPError.
func (s *Applier) Apply(ctx context.Context, in Input) (any, error) {
	start := time.Now()
	req := &hook.Request{
		CallType:  CallType,
		Route:     in.Route,
		Body:      requestData(in),
		Metadata:  in.Metadata,
		Headers:   in.Headers,
		CallID:    ids.UUID(),
		Auth:      in.Auth,
		StartTime: start,
	}
	body, logged, err := s.apply(ctx, req, &in)
	end := time.Now()
	ev := &callback.LogEvent{Request: req, Response: logged, Err: err, StartTime: start, EndTime: end}
	ev.Payload = callback.NewPayload(callback.PayloadInput{
		Request: req, Response: logged, Err: err, StartTime: start, EndTime: end, RequesterIP: in.RequesterIP,
	})
	if err != nil {
		s.callbacks.LogFailure(ctx, ev)
		return nil, err
	}
	s.callbacks.LogSuccess(ctx, ev)
	return body, nil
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

func validate(in *Input) error {
	switch {
	case in.GuardrailName == "":
		return unprocessable("guardrail_name is required")
	case in.Text == nil && len(in.Images) == 0:
		return unprocessable("Provide 'text', 'images', or both.")
	case len(in.Images) > 1:
		return unprocessable("images: provide at most one image")
	}
	switch in.ResponseFormat {
	case "":
		in.ResponseFormat = FormatStandard
	case FormatStandard, FormatNative:
	default:
		return unprocessable(`response_format must be "standard" or "native"`)
	}
	return nil
}

// apply returns the response body, and the response as it is logged.
func (s *Applier) apply(ctx context.Context, req *hook.Request, in *Input) (any, map[string]any, error) {
	if err := validate(in); err != nil {
		return nil, nil, err
	}
	g, found := s.guardrails[in.GuardrailName]
	if !found {
		return nil, nil, &hook.HTTPError{
			StatusCode: http.StatusNotFound,
			Detail:     fmt.Sprintf("Guardrail '%s' not found. Please ensure the guardrail is configured in your LiteLLM proxy.", in.GuardrailName),
		}
	}
	inputType := resolveInputType(in, g.Base().Mode)
	event := guardrail.PreCall
	if inputType == guardrail.InputResponse {
		event = guardrail.PostCall
	}
	if len(in.Images) > 0 {
		if err := scanImages(ctx, g, req, in, inputType, event); err != nil {
			return nil, nil, err
		}
	}
	var out guardrail.Inputs
	if in.Text != nil || len(in.Messages) > 0 {
		text := ""
		if in.Text != nil {
			text = *in.Text
		}
		var err error
		if out, err = guardrail.Apply(ctx, g, guardrail.Inputs{Texts: []string{text}}, req, inputType, event); err != nil {
			return nil, nil, err
		}
	}
	if in.ResponseFormat == FormatNative {
		findings, err := nativeFindings(req, in.GuardrailName)
		if err != nil {
			return nil, nil, err
		}
		return findings, map[string]any{"guardrail_response": findings}, nil
	}
	// the checked text, else the text sent: null for images alone
	var respText any
	if in.Text != nil {
		respText = *in.Text
	}
	if len(out.Texts) > 0 {
		respText = out.Texts[0]
	}
	body := map[string]any{"response_text": respText}
	return body, body, nil
}

// scanImages has g check the images before the text (LiteLLM's scan_images): a guardrail that cannot
// check them refuses the request, so no image passes unchecked.
func scanImages(ctx context.Context, g guardrail.Guardrail, req *hook.Request, in *Input, inputType guardrail.InputType, event guardrail.EventHook) error {
	scanner, ok := g.(guardrail.ImageScanner)
	if !ok {
		return unprocessable(fmt.Sprintf("Guardrail '%s' does not support image scanning.", in.GuardrailName))
	}
	if len(in.Messages) > 0 && in.Text == nil {
		return unprocessable(fmt.Sprintf("Guardrail '%s' scans 'text' and ignores 'messages', so put the text to scan in 'text'.", in.GuardrailName))
	}
	err := guardrail.ScanImages(ctx, scanner, in.Images, req, inputType, event)
	if notScanned, ok := errors.AsType[*guardrail.ImageNotScannedError](err); ok {
		return unprocessable(notScanned.Detail)
	}
	return err
}

// resolveInputType is LiteLLM's: a request checked by a post_call guardrail is checked as a response.
// The native format honours an input_type the client set.
func resolveInputType(in *Input, mode guardrail.Mode) guardrail.InputType {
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
	if requested == string(guardrail.InputResponse) || len(mode) == 1 && mode[0] == guardrail.PostCall {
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
	return &hook.HTTPError{StatusCode: http.StatusUnprocessableEntity, Detail: msg}
}
