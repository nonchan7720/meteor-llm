package handler

import (
	"encoding/json"
	"net"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/applyguardrail"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
)

// maxBody is the largest request body accepted.
const maxBody = 32 << 20

// ApplyGuardrail serves LiteLLM's POST /guardrails/apply_guardrail.
type ApplyGuardrail struct {
	auth    *auth.Authenticator
	service *applyguardrail.Applier
}

// NewApplyGuardrail returns the handler of the guardrail service.
func NewApplyGuardrail(a *auth.Authenticator, s *applyguardrail.Applier) *ApplyGuardrail {
	return &ApplyGuardrail{auth: a, service: s}
}

// Register adds the routes to mux.
func (h *ApplyGuardrail) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /guardrails/apply_guardrail", h.apply)
	mux.HandleFunc("POST /apply_guardrail", h.apply)
}

// applyRequest is the JSON body of LiteLLM's ApplyGuardrailRequest.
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

func (h *ApplyGuardrail) apply(w http.ResponseWriter, r *http.Request) {
	who, err := h.auth.Authenticate(r.Context(), KeyCredential(r))
	if err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}
	var body applyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		apierror.WriteOpenAI(w, &hook.HTTPError{StatusCode: http.StatusUnprocessableEntity, Detail: "invalid request body: " + err.Error()})
		return
	}
	resp, err := h.service.Apply(r.Context(), applyguardrail.Input{
		GuardrailName:  body.GuardrailName,
		Text:           body.Text,
		Images:         body.Images,
		InputType:      body.InputType,
		Messages:       body.Messages,
		Metadata:       body.Metadata,
		ResponseFormat: body.ResponseFormat,
		Route:          r.URL.Path,
		Headers:        r.Header,
		Auth:           who,
		RequesterIP:    ClientIP(r),
	})
	if err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}
	apierror.WriteJSON(w, http.StatusOK, resp)
}

// Health serves LiteLLM's health probes.
func Health(mux *http.ServeMux) { HealthOf(mux, func() error { return nil }) }

// HealthOf registers the health probes of a process that is healthy while healthy returns nil:
// otherwise both probes answer 503 with its error, so that the process is restarted.
func HealthOf(mux *http.ServeMux, healthy func() error) {
	probe := func(w http.ResponseWriter, _ *http.Request) {
		if err := healthy(); err != nil {
			apierror.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unhealthy", "error": err.Error()})
			return
		}
		apierror.WriteJSON(w, http.StatusOK, map[string]any{"status": "healthy"})
	}
	mux.HandleFunc("GET /health/liveliness", probe)
	mux.HandleFunc("GET /health/readiness", probe)
}

// ClientIP is the address r came from.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
