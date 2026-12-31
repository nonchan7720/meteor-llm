package handler

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// maxProxyBody is the largest request body the proxy accepts (images included).
const maxProxyBody = 64 << 20

// LLMProxy serves the OpenAI Responses and Chat Completions APIs, the Anthropic Messages API and
// TypeSafe's System One API.
type LLMProxy struct {
	auth    *auth.Authenticator
	service *proxy.Proxy
	// ModelsCreated is the created time of every model /v1/models lists (LiteLLM's
	// DEFAULT_MODEL_CREATED_AT_TIME).
	ModelsCreated int64
}

// DefaultModelsCreated is LiteLLM's DEFAULT_MODEL_CREATED_AT_TIME default (litellm/constants.py).
const DefaultModelsCreated = 1677610602

// NewLLMProxy returns the handler of the proxy.
func NewLLMProxy(a *auth.Authenticator, s *proxy.Proxy) *LLMProxy {
	return &LLMProxy{auth: a, service: s, ModelsCreated: DefaultModelsCreated}
}

type errorWriter func(http.ResponseWriter, error)

// Register adds the routes to mux, with and without the /v1 prefix as LiteLLM serves them.
func (h *LLMProxy) Register(mux *http.ServeMux) {
	for _, prefix := range []string{"/v1", ""} {
		mux.HandleFunc("POST "+prefix+"/responses", h.create(hook.CallTypeResponses, apierror.WriteOpenAI))
		mux.HandleFunc("POST "+prefix+"/chat/completions", h.create(hook.CallTypeCompletion, apierror.WriteOpenAI))
		mux.HandleFunc("POST "+prefix+"/systemone", h.create(hook.CallTypeSystemOne, apierror.WriteOpenAI))
		mux.HandleFunc("GET "+prefix+"/responses/{id}", h.op(hook.CallTypeGetResponses, ""))
		mux.HandleFunc("DELETE "+prefix+"/responses/{id}", h.op(hook.CallTypeDeleteResponses, ""))
		mux.HandleFunc("POST "+prefix+"/responses/{id}/cancel", h.op(hook.CallTypeCancelResponses, "/cancel"))
		mux.HandleFunc("GET "+prefix+"/responses/{id}/input_items", h.op(hook.CallTypeListInputItems, "/input_items"))
		mux.HandleFunc("GET "+prefix+"/models", h.models)
	}
	mux.HandleFunc("POST /v1/messages", h.create(hook.CallTypeAnthropicMessages, apierror.WriteAnthropic))
	mux.HandleFunc("POST /v1/messages/count_tokens", h.countTokens)
}

func (h *LLMProxy) input(w http.ResponseWriter, r *http.Request, ct hook.CallType, writeErr errorWriter) (proxy.CallInput, bool) {
	cred := KeyCredential(r)
	who, authErr := h.auth.Authenticate(r.Context(), cred)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProxyBody))
	if err != nil && authErr == nil {
		writeErr(w, unreadableBody(err))
		return proxy.CallInput{}, false
	}
	in := proxy.CallInput{
		CallType: ct, Route: r.URL.Path, Body: body, Header: r.Header, Host: r.Host, Auth: who, RequesterIP: ClientIP(r),
	}
	if authErr != nil {
		h.refuse(w, r, in, cred, authErr, writeErr)
		return proxy.CallInput{}, false
	}
	return in, true
}

func unreadableBody(err error) error {
	return &hook.HTTPError{StatusCode: http.StatusRequestEntityTooLarge, Detail: "request body too large or unreadable: " + err.Error()}
}

// refuse answers a call whose key did not authenticate, logging it as a failure of that key.
func (h *LLMProxy) refuse(w http.ResponseWriter, r *http.Request, in proxy.CallInput, cred auth.Credential, authErr error, writeErr errorWriter) {
	in.Auth = hook.UserAPIKeyAuth{}
	if cred.Key != "" {
		in.Auth.APIKeyHash = apikey.Hash(cred.Key)
	}
	writeError(r.Context(), w, writeErr, h.service.Refuse(r.Context(), in, newSink(w), authErr))
}

func (h *LLMProxy) create(ct hook.CallType, writeErr errorWriter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, ok := h.input(w, r, ct, writeErr)
		if !ok {
			return
		}
		if err := h.service.Create(r.Context(), in, newSink(w)); err != nil {
			writeError(r.Context(), w, writeErr, err)
		}
	}
}

func (h *LLMProxy) countTokens(w http.ResponseWriter, r *http.Request) {
	in, ok := h.input(w, r, hook.CallTypeAnthropicCountTokens, apierror.WriteAnthropic)
	if !ok {
		return
	}
	if err := h.service.CountTokens(r.Context(), in, newSink(w)); err != nil {
		writeError(r.Context(), w, apierror.WriteAnthropic, err)
	}
}

func (h *LLMProxy) op(ct hook.CallType, suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cred := KeyCredential(r)
		who, err := h.auth.Authenticate(r.Context(), cred)
		if err != nil {
			h.refuse(w, r, proxy.CallInput{CallType: ct, Route: r.URL.Path, Header: r.Header, Host: r.Host, RequesterIP: ClientIP(r)}, cred, err, apierror.WriteOpenAI)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProxyBody))
		if err != nil {
			apierror.WriteOpenAI(w, unreadableBody(err))
			return
		}
		err = h.service.ResponsesOp(r.Context(), proxy.OpInput{
			CallType: ct, Method: r.Method, ResponseID: r.PathValue("id"), Suffix: suffix, Query: r.URL.RawQuery, Body: body,
			// logged with the id as a parameter (normalize_request_route)
			Route: strings.TrimSuffix(r.URL.Path, r.PathValue("id")+suffix) + "{response_id}" + suffix, Header: r.Header, Auth: who, RequesterIP: ClientIP(r),
		}, newSink(w))
		if err != nil {
			writeError(r.Context(), w, apierror.WriteOpenAI, err)
		}
	}
}

// models is OpenAI's model list of the configured model groups.
func (h *LLMProxy) models(w http.ResponseWriter, r *http.Request) {
	if _, err := h.auth.Authenticate(r.Context(), KeyCredential(r)); err != nil {
		apierror.WriteOpenAI(w, err)
		return
	}
	// create_model_info_response: every model created at one time, owned by "openai", with the mode
	// and context window LiteLLM knows of it (none it does not know)
	data := []map[string]any{}
	for _, m := range h.service.ListedModels() {
		entry := map[string]any{"id": m.Name, "object": "model", "created": h.ModelsCreated, "owned_by": "openai"}
		if m.Mode != nil {
			entry["mode"] = *m.Mode
		}
		// a *big.Int, which is written as the number it is however wide
		if m.MaxInputTokens != nil {
			entry["max_input_tokens"] = m.MaxInputTokens
		}
		if m.MaxOutputTokens != nil {
			entry["max_output_tokens"] = m.MaxOutputTokens
		}
		data = append(data, entry)
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// writeError writes err unless the client is gone.
func writeError(ctx context.Context, w http.ResponseWriter, write errorWriter, err error) {
	if ctx.Err() != nil {
		return
	}
	write(w, err)
}

// sink is an http.ResponseWriter that flushes.
type sink struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func newSink(w http.ResponseWriter) *sink {
	return &sink{ResponseWriter: w, rc: http.NewResponseController(w)}
}

func (s *sink) Flush() {
	_ = s.rc.Flush()
}
