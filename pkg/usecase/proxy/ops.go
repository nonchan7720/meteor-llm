package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/counttokens"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// OpInput is a call on a stored response: GET or DELETE /v1/responses/{id},
// POST /v1/responses/{id}/cancel, GET /v1/responses/{id}/input_items.
type OpInput struct {
	CallType hook.CallType
	Method   string
	// ResponseID is the id the client has (as the proxy encoded it, or the provider's).
	ResponseID string
	// Suffix is the path after the id ("", "/cancel" or "/input_items").
	Suffix      string
	Query       string
	Route       string
	Header      http.Header
	Auth        hook.UserAPIKeyAuth
	RequesterIP string
}

// ResponsesOp forwards a call on a stored response to the deployment that made it.
func (s *Proxy) ResponsesOp(ctx context.Context, in OpInput, w Sink) error {
	c := &call{s: s, in: CallInput{CallType: in.CallType, Route: in.Route, Header: in.Header, Auth: in.Auth, RequesterIP: in.RequesterIP},
		req: &hook.Request{CallType: in.CallType, Route: in.Route, Headers: in.Header, CallID: ids.UUID(), Auth: in.Auth, StartTime: time.Now()}}
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	if c.s.spend != nil {
		// a background response read is charged to the scopes the read names: a read whose headers
		// name none it may is refused, as a call is, rather than charged to none
		scopes, err := c.costScopes()
		if err != nil {
			return c.fail(ctx, w, err)
		}
		c.scopes = scopes
	}
	if err := c.op(ctx, in, w); err != nil {
		return c.fail(ctx, w, err)
	}
	return nil
}

func (c *call) op(ctx context.Context, in OpInput, w Sink) error {
	original := llm.OriginalResponseID(in.ResponseID)
	dep, err := c.s.responseDeployment(in.ResponseID)
	if err != nil {
		return err
	}
	c.deployment = dep
	c.req.Model = dep.ModelName
	w.Header().Set("x-litellm-model-id", dep.ID)
	resp, err := c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: dep,
		Method:     in.Method,
		Path:       "/responses/" + original + in.Suffix,
		Query:      in.Query,
		Header:     forwardHeaders(dep.API(in.CallType), in.Header),
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return providerError(dep.Provider, resp)
	}
	raw, err := io.ReadAll(resp.Body)
	c.completionStart = time.Now()
	if err != nil {
		return unreachable(ctx, dep.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if dec.Decode(&body) == nil && body != nil {
		c.response = body
		if id, _ := body["id"].(string); id == original && id != "" {
			body["id"] = c.responseID(id)
			if raw, err = json.Marshal(body); err != nil {
				return err
			}
		}
	}
	c.writeHeader(ctx, w, resp.Header, body, resp.StatusCode)
	_, _ = w.Write(raw)
	c.logSuccess(ctx)
	return nil
}

// responseDeployment is the deployment that holds a response: the one its id names, else the only
// OpenAI deployment.
func (s *Proxy) responseDeployment(responseID string) (llm.Deployment, error) {
	if d, ok := llm.DecodeResponseID(responseID); ok {
		if dep, ok := s.deployments.FindByID(d.ModelID); ok {
			if !dep.StoresResponses() {
				// a response translated from another API: nothing stores it
				return llm.Deployment{}, &hook.HTTPError{StatusCode: http.StatusNotFound,
					Detail: fmt.Sprintf("response %s was made by the %s deployment %s, which stores no responses", responseID, dep.Provider, dep.ID)}
			}
			return dep, nil
		}
		return llm.Deployment{}, badRequest(fmt.Sprintf("the deployment of response %s (model_id=%s) is not configured", responseID, d.ModelID))
	}
	if deps := s.deployments.OfProvider(llm.ProviderOpenAI); len(deps) == 1 {
		return deps[0], nil
	}
	return llm.Deployment{}, badRequest(fmt.Sprintf("response %s was not created through this proxy, and several deployments could hold it", responseID))
}

// CountTokens counts the tokens of POST /v1/messages/count_tokens with the model's deployment, as
// LiteLLM's AnthropicTokenCounter does: the request is rebuilt for Anthropic's count_tokens API
// (counttokens.Build) and the answer is the provider's count, not its reply. No guardrail runs and
// nothing is logged: no model answers.
func (s *Proxy) CountTokens(ctx context.Context, in CallInput, w Sink) error {
	c := &call{s: s, in: in, req: &hook.Request{CallType: in.CallType, Route: in.Route, Headers: in.Header, Auth: in.Auth, CallID: ids.UUID()}}
	// the call has an id as any other, but a body that is no JSON object (see fail)
	w.Header().Set("x-litellm-call-id", c.req.CallID)
	if err := c.countTokensCall(ctx, w); err != nil {
		if c.unreadable {
			w.Header().Del("x-litellm-call-id")
		}
		return countTokensError(err, in.Header.Get("X-Request-Id"))
	}
	return nil
}

func (c *call) countTokensCall(ctx context.Context, w Sink) error {
	parseErr := c.parse()
	if parseErr != nil && c.req.Body == nil {
		return parseErr
	}
	// _count_tokens checks the body before it routes the model
	if err := counttokens.Validate(c.req.Body); err != nil {
		return err
	}
	if c.unknownModel && c.s.tokens != nil {
		answer, err := counttokens.Estimate(c.in.Body, c.s.tokens)
		if errors.Is(err, tokens.ErrOtherCount) {
			return parseErr
		}
		if err != nil {
			return err
		}
		writeCount(w, answer)
		return nil
	}
	if parseErr != nil {
		return parseErr
	}
	if err := c.use(c.deployment); err != nil {
		return err
	}
	if c.bridge != nil {
		return badRequest(fmt.Sprintf("model=%s is an %s deployment, which cannot count tokens of a Messages request", c.req.Model, c.deployment.Provider))
	}
	count, err := counttokens.Build(c.req.Body, counttokens.Options{
		Model: c.deployment.UpstreamModel, APIBase: c.deployment.APIBase, Drop: c.dropsParams(),
	})
	if err != nil {
		return err
	}
	body, err := translate.Marshal(count.Body)
	if err != nil {
		return err
	}
	dep := c.deployment
	// get_count_tokens_headers builds the call's headers itself: the client's anthropic-version and
	// anthropic-beta and the deployment's extra_headers are not sent
	dep.ExtraHeaders = nil
	resp, err := c.gatewaySend(ctx, llm.UpstreamRequest{
		Deployment: dep,
		Method:     http.MethodPost,
		Path:       upstreamPath(c.in.CallType),
		Header:     http.Header{"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {count.Betas}},
		Body:       body,
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return unreachable(ctx, c.deployment.Provider, err)
	}
	if resp.StatusCode != http.StatusOK {
		// handle_count_tokens_request raises any other status as the provider's error, its text the
		// message (_provider_count_outcome names an empty one)
		message := string(raw)
		if message == "" {
			message = fmt.Sprintf("The provider's count API answered %d with no error message", resp.StatusCode)
		}
		return &hook.ServiceError{Service: string(c.deployment.Provider), StatusCode: resp.StatusCode, Message: message}
	}
	answer, err := counttokens.Answer(raw)
	if err != nil {
		return err
	}
	writeCount(w, answer)
	return nil
}

// writeCount answers a count. The answer is the proxy's own: none of the provider's headers is passed on.
func writeCount(w Sink, answer []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
}

// countTokensError is err as LiteLLM's count_tokens answers every failure of the route
// (_anthropic_error_json_response): an Anthropic error envelope built from its message
// (counttokens.ErrorBody), with none of the provider's headers. An error that is none of the
// proxy's is left as it is (a bare 500).
func countTokensError(err error, requestID string) error {
	status, message, _, ok := hook.Describe(err)
	if !ok {
		return err
	}
	body, mErr := counttokens.ErrorBody(status, message, requestID)
	if mErr != nil {
		return err
	}
	service := "proxy"
	if se, isService := errors.AsType[*hook.ServiceError](err); isService {
		service = se.Service
	}
	return &hook.ServiceError{Service: service, StatusCode: status, Message: message, Body: body}
}
