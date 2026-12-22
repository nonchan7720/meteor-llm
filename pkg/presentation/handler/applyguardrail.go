package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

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
	Text           string           `json:"text"`
	Images         []string         `json:"images"`
	InputType      *string          `json:"input_type"`
	Messages       []map[string]any `json:"messages"`
	Metadata       map[string]any   `json:"metadata"`
	ResponseFormat string           `json:"response_format"`
}

// readApplyRequest reads an apply_guardrail request, refused as FastAPI refuses it.
func readApplyRequest(w http.ResponseWriter, r *http.Request) (applyRequest, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return applyRequest{}, &hook.HTTPError{StatusCode: http.StatusRequestEntityTooLarge, Detail: "request body too large or unreadable: " + err.Error()}
	}
	e := &validationError{}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		if len(raw) == 0 {
			e.add("Field required", "missing", "body")
		} else {
			e.add("JSON decode error", "json_invalid", "body", decodeErrorPosition(raw, err))
		}
		return applyRequest{}, e
	}
	fields, ok := v.(map[string]any)
	if !ok {
		e.add("Input should be a valid dictionary or object to extract fields from", "model_attributes_type", "body")
		return applyRequest{}, e
	}
	validateApply(e, fields)
	if err := e.orNil(); err != nil {
		return applyRequest{}, err
	}
	out := applyRequest{ResponseFormat: applyguardrail.FormatStandard}
	if err := json.Unmarshal(raw, &out); err != nil {
		return applyRequest{}, &hook.HTTPError{StatusCode: http.StatusUnprocessableEntity, Detail: "invalid request body: " + err.Error()}
	}
	if _, ok := fields["text"]; !ok && len(out.Images) == 0 {
		return applyRequest{}, invalidBody("Provide 'text', 'images', or both.")
	}
	return out, nil
}

// piiEntities are the entities a request may name (LiteLLM's PiiEntityType). Bedrock's guardrails read none.
var piiEntities = strings.Fields(`
	CREDIT_CARD CRYPTO DATE_TIME EMAIL_ADDRESS IBAN_CODE IP_ADDRESS NRP LOCATION PERSON PHONE_NUMBER
	MEDICAL_LICENSE URL MAC_ADDRESS UUID US_BANK_NUMBER US_DRIVER_LICENSE US_ITIN US_PASSPORT US_SSN US_MBI
	US_NPI UK_NHS UK_NINO UK_PASSPORT UK_POSTCODE UK_VEHICLE_REGISTRATION UK_DRIVING_LICENCE ES_NIF ES_NIE
	ES_PASSPORT IT_FISCAL_CODE IT_DRIVER_LICENSE IT_VAT_CODE IT_PASSPORT IT_IDENTITY_CARD PL_PESEL SG_NRIC_FIN
	SG_UEN AU_ABN AU_ACN AU_TFN AU_MEDICARE IN_PAN IN_AADHAAR IN_VEHICLE_REGISTRATION IN_VOTER IN_PASSPORT
	IN_GSTIN FI_PERSONAL_IDENTITY_CODE DE_TAX_ID DE_TAX_NUMBER DE_VAT_ID DE_PASSPORT DE_ID_CARD DE_FUEHRERSCHEIN
	DE_SOCIAL_SECURITY DE_HEALTH_INSURANCE DE_LANR DE_BSNR DE_KFZ DE_HANDELSREGISTER DE_PLZ KR_RRN KR_FRN
	KR_PASSPORT KR_DRIVER_LICENSE KR_BRN CA_SIN SE_PERSONNUMMER SE_ORGANISATIONSNUMMER TH_TNIN TR_NATIONAL_ID
	TR_LICENSE_PLATE NG_NIN NG_VEHICLE_REGISTRATION PH_TIN PH_UMID PH_PASSPORT ZA_ID_NUMBER`)

// validateApply adds to e what is wrong with the fields of an apply_guardrail request.
func validateApply(e *validationError, fields map[string]any) {
	text := func(name string, required bool) {
		v, set := fields[name]
		if _, ok := v.(string); !set && required {
			e.add("Field required", "missing", "body", name)
		} else if set && !ok {
			e.add("Input should be a valid string", "string_type", "body", name)
		}
	}
	text("guardrail_name", true)
	text("text", false)
	if v := fields["images"]; v != nil {
		images, ok := v.([]any)
		switch {
		case !ok:
			e.add("Input should be a valid tuple", "tuple_type", "body", "images")
		case len(images) > 1:
			e.add("Tuple should have at most 1 item after validation, not "+strconv.Itoa(len(images)), "too_long", "body", "images")
		case len(images) == 1:
			if _, ok := images[0].(string); !ok {
				e.add("Input should be a valid string", "string_type", "body", "images", 0)
			}
		}
	}
	if fields["language"] != nil {
		text("language", false)
	}
	if v := fields["entities"]; v != nil {
		entities, ok := v.([]any)
		if !ok {
			e.add("Input should be a valid list", "list_type", "body", "entities")
		}
		for i, entity := range entities {
			if name, _ := entity.(string); !slices.Contains(piiEntities, name) {
				last := len(piiEntities) - 1
				e.add("Input should be '"+strings.Join(piiEntities[:last], "', '")+"' or '"+piiEntities[last]+"'", "enum", "body", "entities", i)
			}
		}
	}
	text("input_type", false)
	if v := fields["messages"]; v != nil {
		messages, ok := v.([]any)
		if !ok {
			e.add("Input should be a valid list", "list_type", "body", "messages")
		}
		for i, m := range messages {
			if _, ok := m.(map[string]any); !ok {
				e.add("Input should be a valid dictionary", "dict_type", "body", "messages", i)
			}
		}
	}
	if v := fields["metadata"]; v != nil {
		if _, ok := v.(map[string]any); !ok {
			e.add("Input should be a valid dictionary", "dict_type", "body", "metadata")
		}
	}
	if v, set := fields["response_format"]; set && v != applyguardrail.FormatStandard && v != applyguardrail.FormatNative {
		e.add("Input should be 'standard' or 'native'", "enum", "body", "response_format")
	}
}

func (h *ApplyGuardrail) apply(w http.ResponseWriter, r *http.Request) {
	who, err := h.auth.Authenticate(r.Context(), KeyCredential(r))
	if err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}
	body, err := readApplyRequest(w, r)
	if v, ok := errors.AsType[*validationError](err); ok {
		apierror.WriteJSON(w, http.StatusUnprocessableEntity, v.body())
		return
	}
	if err != nil {
		apierror.WriteOpenAI(w, err)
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
		Host:           r.Host,
		Auth:           who,
		RequesterIP:    ClientIP(r),
	})
	if err != nil {
		apierror.WriteOpenAI(w, asHTTPException(err))
		return
	}
	apierror.WriteJSON(w, http.StatusOK, resp)
}

// asHTTPException is err as LiteLLM answers an HTTPException of this route (status_typed_proxy_exception):
// its detail, findings and all, is the message, and an unknown guardrail is a bad request by type.
func asHTTPException(err error) error {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		return err
	}
	out := *he
	out.Class = hook.ClassHTTPException
	pe := &hook.ProxyError{StatusCode: he.StatusCode, Message: strings.TrimPrefix(out.Error(), strconv.Itoa(he.StatusCode)+": ")}
	if he.StatusCode == http.StatusNotFound {
		pe.Type = "invalid_request_error"
	}
	return pe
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
