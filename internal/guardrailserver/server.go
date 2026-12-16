// Package guardrailserver serves guardrails on their own, without proxying model calls: LiteLLM's
// POST /guardrails/apply_guardrail (and /apply_guardrail).
package guardrailserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/internal/apierror"
	"github.com/nonchan7720/meteor-llm/internal/auth"
	"github.com/nonchan7720/meteor-llm/internal/ids"
	"github.com/nonchan7720/meteor-llm/pkg/callback"
	"github.com/nonchan7720/meteor-llm/pkg/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/hook"
)

// CallType is the call type of an apply_guardrail request in the logging payload.
const CallType hook.CallType = "apply_guardrail"

// maxBody is the largest request body accepted.
const maxBody = 32 << 20

// Server serves the guardrails.
type Server struct {
	guardrails map[string]guardrail.Guardrail
	auth       *auth.Authenticator
	callbacks  *callback.Manager
	logger     *slog.Logger
}

// New returns a server of the guardrails.
func New(gs []guardrail.Guardrail, a *auth.Authenticator, callbacks *callback.Manager, logger *slog.Logger) *Server {
	s := &Server{guardrails: map[string]guardrail.Guardrail{}, auth: a, callbacks: callbacks, logger: logger}
	for _, g := range gs {
		s.guardrails[g.Base().Name] = g
	}
	return s
}

// Handler is the HTTP handler of the server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /guardrails/apply_guardrail", s.applyGuardrail)
	mux.HandleFunc("POST /apply_guardrail", s.applyGuardrail)
	mux.HandleFunc("GET /health/liveliness", ok)
	mux.HandleFunc("GET /health/readiness", ok)
	return mux
}

func ok(w http.ResponseWriter, _ *http.Request) {
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"status": "healthy"})
}

// applyRequest is LiteLLM's ApplyGuardrailRequest.
type applyRequest struct {
	GuardrailName  string           `json:"guardrail_name"`
	Text           *string          `json:"text"`
	Images         []string         `json:"images"`
	Language       string           `json:"language"`
	InputType      *string          `json:"input_type"`
	Messages       []map[string]any `json:"messages"`
	Metadata       map[string]any   `json:"metadata"`
	ResponseFormat string           `json:"response_format"`
}

func (s *Server) applyGuardrail(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	who, err := s.auth.Authenticate(r)
	if err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}
	var in applyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&in); err != nil {
		apierror.WriteOpenAI(w, unprocessable("invalid request body: "+err.Error()))
		return
	}
	if err := in.validate(); err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}

	reqBody := map[string]any{}
	if in.Messages != nil {
		reqBody["messages"] = in.Messages
	}
	if in.Metadata != nil {
		reqBody["metadata"] = in.Metadata
	}
	req := &hook.Request{
		CallType:  CallType,
		Route:     r.URL.Path,
		Body:      reqBody,
		Metadata:  in.Metadata,
		Headers:   r.Header,
		CallID:    ids.UUID(),
		Auth:      who,
		StartTime: start,
	}
	body, logged, err := s.run(r, req, &in)
	payloadIn := callback.PayloadInput{
		Request: req, Response: logged, Err: err, StartTime: start, EndTime: time.Now(),
		RequesterIP: clientIP(r),
	}
	ev := &callback.LogEvent{Request: req, Response: logged, Err: err, StartTime: start, EndTime: payloadIn.EndTime}
	ev.Payload = callback.NewPayload(payloadIn)
	if err != nil {
		s.callbacks.LogFailure(r.Context(), ev)
		apierror.WriteOpenAI(w, err)
		return
	}
	s.callbacks.LogSuccess(r.Context(), ev)
	apierror.WriteJSON(w, http.StatusOK, body)
}

func (in *applyRequest) validate() error {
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
		in.ResponseFormat = "standard"
	case "standard", "native":
	default:
		return unprocessable(`response_format must be "standard" or "native"`)
	}
	return nil
}

// run applies the guardrail. It returns the response body, and the response as it is logged.
func (s *Server) run(r *http.Request, req *hook.Request, in *applyRequest) (any, map[string]any, error) {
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
	text := ""
	if in.Text != nil {
		text = *in.Text
	}
	inputs := guardrail.Inputs{Images: in.Images}
	if in.Text != nil || len(in.Messages) > 0 {
		inputs.Texts = []string{text}
	}
	out, err := guardrail.Apply(r.Context(), g, inputs, req, inputType, event)
	if err != nil {
		return nil, nil, err
	}
	if in.ResponseFormat == "native" {
		findings, err := nativeFindings(req, in.GuardrailName)
		if err != nil {
			return nil, nil, err
		}
		return findings, map[string]any{"guardrail_response": findings}, nil
	}
	respText := text
	if len(out.Texts) > 0 {
		respText = out.Texts[0]
	}
	body := map[string]any{"response_text": respText}
	return body, body, nil
}

// resolveInputType is LiteLLM's: a request checked by a post_call guardrail is checked as a response.
// The native format honours an input_type the client set.
func resolveInputType(in *applyRequest, mode guardrail.Mode) guardrail.InputType {
	if in.ResponseFormat == "native" && in.InputType != nil {
		if *in.InputType == "response" {
			return guardrail.InputResponse
		}
		return guardrail.InputRequest
	}
	requested := "request"
	if in.InputType != nil {
		requested = *in.InputType
	}
	if requested == "request" && len(mode) == 1 && mode[0] == guardrail.PostCall {
		return guardrail.InputResponse
	}
	if requested == "response" {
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

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
