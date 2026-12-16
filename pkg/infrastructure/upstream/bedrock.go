package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/auth/bearer"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
)

// bedrockAnthropicVersion is the version Bedrock's InvokeModel takes for Claude.
const bedrockAnthropicVersion = "bedrock-2023-05-31"

// bedrockFields are the fields of a Messages request Bedrock's InvokeModel takes for Claude
// (LiteLLM's AmazonAnthropicClaudeMessagesConfig); the others are dropped.
var bedrockFields = []string{
	"anthropic_version", "max_tokens", "messages", "anthropic_beta", "system", "stop_sequences", "temperature",
	"top_p", "top_k", "tools", "tool_choice", "thinking", "metadata", "output_config", "safeguards",
	"context_management", "compaction",
}

// bedrockBetas maps an anthropic-beta of the Anthropic API to the one Bedrock takes, as LiteLLM's
// anthropic_beta_headers_config.json; a beta not here is one Bedrock does not take, and is dropped.
var bedrockBetas = map[string]string{
	"advanced-tool-use-2025-11-20":              "tool-search-tool-2025-10-19",
	"compact-2026-01-12":                        "compact-2026-01-12",
	"compact-2026-09-04":                        "compact-2026-09-04",
	"computer-use-2025-01-24":                   "computer-use-2025-01-24",
	"computer-use-2025-11-24":                   "computer-use-2025-11-24",
	"context-1m-2025-08-07":                     "context-1m-2025-08-07",
	"context-management-2025-06-27":             "context-management-2025-06-27",
	"dangerous-tool-use-2026-09-03":             "dangerous-tool-use-2026-09-03",
	"effort-2025-11-24":                         "effort-2025-11-24",
	"fine-grained-tool-streaming-2025-05-14":    "fine-grained-tool-streaming-2025-05-14",
	"inline-tools-2026-09-15":                   "inline-tools-2026-09-15",
	"mid-conversation-output-config-2026-07-01": "mid-conversation-output-config-2026-07-01",
	"mid-conversation-tool-changes-2026-07-01":  "mid-conversation-tool-changes-2026-07-01",
	"server-side-fallback-2026-06-01":           "server-side-fallback-2026-06-01",
	"thinking-binding-controls-2026-08-01":      "thinking-binding-controls-2026-08-01",
	"thinking-display-updates-2026-08-18":       "thinking-display-updates-2026-08-18",
	"tool-search-tool-2025-10-19":               "tool-search-tool-2025-10-19",
}

// bedrockRoutes are LiteLLM's routing prefixes, not part of the model id.
var bedrockRoutes = []string{"bedrock/", "chat_completions/", "converse/", "invoke/", "openai/", "mantle/", "nova-2/", "nova/"}

// awsRegion is the shape of an AWS region name (us-east-1, us-gov-west-1, ap-southeast-2, ...).
var awsRegion = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]?)?-[a-z]+-\d+$`)

// BedrockModel is the model id Bedrock takes for a deployment's model, and the region the model
// names (in an ARN, or as a <region>/<model-id> path), as LiteLLM's get_bedrock_model_id.
func BedrockModel(model string) (id, region string) {
	for _, p := range bedrockRoutes {
		if rest, ok := strings.CutPrefix(model, p); ok {
			model = rest
		}
	}
	if r, rest, ok := strings.Cut(model, "/"); ok && awsRegion.MatchString(r) {
		region, model = r, rest
	}
	if strings.HasPrefix(model, "arn:") {
		if parts := strings.Split(model, ":"); len(parts) > 3 && region == "" {
			region = parts[3]
		}
		return model, region
	}
	return strings.Replace(model, "invoke/", "", 1), region
}

// BedrockInvokeBody is the InvokeModel body of a Messages request: the model and stream go, the
// version and the betas Bedrock takes go in the body, cache_control loses scope (Bedrock refuses
// it), and the fields Bedrock does not take go.
//
// Unlike LiteLLM, which drops a cache_control ttl on models it does not know to take one, the ttl
// is kept: the client asked for it, and Bedrock is the one to say whether the model takes it.
func BedrockInvokeBody(body []byte, header http.Header) (out []byte, stream bool, err error) {
	var req map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return nil, false, err
	}
	stream, _ = req["stream"].(bool)
	if _, ok := req["anthropic_version"]; !ok {
		req["anthropic_version"] = bedrockAnthropicVersion
	}
	if betas := bedrockBetaList(header.Values("Anthropic-Beta")); len(betas) > 0 {
		req["anthropic_beta"] = betas
	} else {
		delete(req, "anthropic_beta")
	}
	if tools, ok := req["tools"].([]any); ok {
		dropCacheScope(tools)
	}
	if system, ok := req["system"].([]any); ok {
		dropCacheScope(system)
	}
	if messages, ok := req["messages"].([]any); ok {
		for _, m := range messages {
			if m, ok := m.(map[string]any); ok {
				if content, ok := m["content"].([]any); ok {
					dropCacheScope(content)
				}
			}
		}
	}
	for k := range req {
		if !slices.Contains(bedrockFields, k) {
			delete(req, k)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return nil, false, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), stream, nil
}

// bedrockBetaList reads anthropic-beta headers (comma lists, or JSON arrays as LiteLLM also
// takes) and maps them to the betas Bedrock takes, sorted.
func bedrockBetaList(values []string) []string {
	var names []string
	for _, v := range values {
		var list []string
		if err := json.Unmarshal([]byte(v), &list); err == nil {
			names = append(names, list...)
			continue
		}
		names = append(names, strings.Split(v, ",")...)
	}
	var out []string
	for _, n := range names {
		if b, ok := bedrockBetas[strings.TrimSpace(n)]; ok && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

func dropCacheScope(blocks []any) {
	for _, b := range blocks {
		if b, ok := b.(map[string]any); ok {
			if cc, ok := b["cache_control"].(map[string]any); ok {
				delete(cc, "scope")
			}
		}
	}
}

// bedrockClients are the Bedrock runtime clients of the deployments, by bedrockClientKey.
type bedrockClients struct {
	mu    sync.Mutex
	conns map[string]*bedrockConn
}

// bedrockConn is a deployment's AWS configuration and its runtime client.
type bedrockConn struct {
	cfg    aws.Config
	client *bedrockruntime.Client
}

func (g *Gateway) bedrockConn(ctx context.Context, d llm.Deployment, modelRegion string) (*bedrockConn, error) {
	key := bedrockClientKey(d, modelRegion)
	g.bedrock.mu.Lock()
	defer g.bedrock.mu.Unlock()
	if c, ok := g.bedrock.conns[key]; ok {
		return c, nil
	}
	region := d.AWS.Region
	if region == "" {
		region = modelRegion
	}
	cfg, err := awsconfig.FromCredentials(ctx, awsconfig.Credentials{
		Region: region, AccessKeyID: d.AWS.AccessKeyID, SecretAccessKey: d.AWS.SecretAccessKey,
		SessionToken: d.AWS.SessionToken, ProfileName: d.AWS.ProfileName, RoleName: d.AWS.RoleName,
		SessionName: d.AWS.SessionName, ExternalID: d.AWS.ExternalID,
	})
	if err != nil {
		return nil, fmt.Errorf("bedrock: aws configuration of %s: %w", d.ID, err)
	}
	client := bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		o.HTTPClient = g.client
		// LiteLLM sends Bedrock its requests over its own HTTP client, without botocore's retries
		o.Retryer = aws.NopRetryer{}
		if e := invokeEndpoint(d); e != "" {
			o.BaseEndpoint = aws.String(e)
		}
		if d.APIKey != "" {
			// a Bedrock API key is a bearer token instead of a signature
			o.BearerAuthTokenProvider = bearer.StaticTokenProvider{Token: bearer.Token{Value: d.APIKey}}
			o.AuthSchemePreference = []string{"httpBearerAuth"}
		}
	})
	c := &bedrockConn{cfg: cfg, client: client}
	if g.bedrock.conns == nil {
		g.bedrock.conns = map[string]*bedrockConn{}
	}
	g.bedrock.conns[key] = c
	return c, nil
}

// invokeEndpoint is the endpoint of LiteLLM's invoke route: api_base, else
// aws_bedrock_runtime_endpoint, else AWS_BEDROCK_RUNTIME_ENDPOINT; "" for the region's.
func invokeEndpoint(d llm.Deployment) string {
	return cmpOr(d.APIBase, d.AWS.RuntimeEndpoint, os.Getenv("AWS_BEDROCK_RUNTIME_ENDPOINT"))
}

// bedrockClientKey keys a deployment's client on everything the client is built from, so two
// deployments that share an id never share credentials, a region or an endpoint.
func bedrockClientKey(d llm.Deployment, modelRegion string) string {
	return fmt.Sprintf("%q", []string{
		d.ID, modelRegion, d.APIKey, d.APIBase, d.AWS.Region, d.AWS.AccessKeyID, d.AWS.SecretAccessKey, d.AWS.SessionToken,
		d.AWS.ProfileName, d.AWS.RoleName, d.AWS.SessionName, d.AWS.ExternalID, d.AWS.RuntimeEndpoint,
	})
}

func cmpOr(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// sendBedrock sends a Messages request to Bedrock's InvokeModel, or InvokeModelWithResponseStream
// whose chunks are written back as the Messages API's server-sent events.
func (g *Gateway) sendBedrock(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	d := req.Deployment
	if req.Method == http.MethodPost && req.Path == llm.BedrockConversePath {
		return g.sendConverse(ctx, req)
	}
	if req.Method != http.MethodPost || req.Path != "/v1/messages" {
		return nil, fmt.Errorf("bedrock: %s %s is not sent to Bedrock", req.Method, req.Path)
	}
	body, stream, err := BedrockInvokeBody(req.Body, req.Header)
	if err != nil {
		return bedrockError(http.StatusBadRequest, "ValidationException", "the request body is not a JSON object: "+err.Error()), nil
	}
	modelID, modelRegion := BedrockModel(d.UpstreamModel)
	conn, err := g.bedrockConn(ctx, d, modelRegion)
	if err != nil {
		return nil, err
	}
	client := conn.client
	cancel := func() {}
	if t := d.Timeout; t > 0 {
		ctx, cancel = context.WithTimeout(ctx, t)
	}
	var header http.Header
	capture := func(o *bedrockruntime.Options) { o.APIOptions = append(o.APIOptions, captureHeader(&header)) }
	if !stream {
		out, err := client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
			ModelId: aws.String(modelID), Body: body,
			ContentType: aws.String("application/json"), Accept: aws.String("application/json"),
		}, capture)
		cancel()
		if err != nil {
			return apiErrorResponse(err)
		}
		return &llm.UpstreamResponse{
			StatusCode: http.StatusOK,
			Header:     withContentType(header, cmpOr(aws.ToString(out.ContentType), "application/json")),
			Body:       io.NopCloser(bytes.NewReader(out.Body)),
		}, nil
	}
	out, err := client.InvokeModelWithResponseStream(ctx, &bedrockruntime.InvokeModelWithResponseStreamInput{
		ModelId: aws.String(modelID), Body: body,
		ContentType: aws.String("application/json"), Accept: aws.String("application/json"),
	}, capture)
	if err != nil {
		cancel()
		return apiErrorResponse(err)
	}
	events := out.GetStream()
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		defer func() { _ = events.Close() }()
		for e := range events.Events() {
			chunk, ok := e.(*types.ResponseStreamMemberChunk)
			if !ok {
				continue
			}
			if _, err := pw.Write(sse(chunk.Value.Bytes)); err != nil {
				return
			}
		}
		if err := events.Err(); err != nil {
			_, _ = pw.Write(sse(streamError(err)))
		}
		_ = pw.Close()
	}()
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     withContentType(header, "text/event-stream"),
		Body:       &closeReader{Reader: pr, close: func() error { cancel(); return pr.Close() }},
	}, nil
}

// captureHeader keeps Bedrock's response headers (its request id, token counts, ...) in *h.
func captureHeader(h *http.Header) func(*middleware.Stack) error {
	return func(stack *middleware.Stack) error {
		return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("meteorCaptureHeader",
			func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
				out, md, err := next.HandleDeserialize(ctx, in)
				if resp, ok := out.RawResponse.(*smithyhttp.Response); ok {
					*h = resp.Header.Clone()
				}
				return out, md, err
			}), middleware.After)
	}
}

// withContentType is Bedrock's response headers with the content type of the body written back;
// the length and encoding of Bedrock's body are not the written body's.
func withContentType(h http.Header, contentType string) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, k := range []string{"Content-Length", "Content-Encoding", "Transfer-Encoding"} {
		out.Del(k)
	}
	out.Set("Content-Type", contentType)
	return out
}

// sse is a Messages API event: the event's type names it.
func sse(data []byte) []byte {
	var e struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(data, &e)
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", e.Type, data)
}

// streamError is the Messages API's error event of a Bedrock stream that broke.
func streamError(err error) []byte {
	status := http.StatusInternalServerError
	if ae, ok := errors.AsType[smithy.APIError](err); ok {
		switch ae.ErrorCode() {
		case "ThrottlingException", "ModelNotReadyException":
			status = http.StatusTooManyRequests
		case "ServiceUnavailableException", "ModelStreamErrorException":
			status = http.StatusServiceUnavailable
		case "ValidationException":
			status = http.StatusBadRequest
		}
	}
	return anthropicError(status, err.Error())
}

// anthropicError is the Messages API's error of a status.
func anthropicError(status int, msg string) []byte {
	typ := "api_error"
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		typ = "invalid_request_error"
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		typ = "request_too_large"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		typ = "overloaded_error"
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(errorBody{Type: "error", Error: errorDetail{Type: typ, Message: msg}})
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

type errorBody struct {
	Type  string      `json:"type"`
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// apiErrorResponse is Bedrock's error answer as the provider's response, with its status and
// headers; an error that is not Bedrock's answer (the network, a deadline, getting credentials from
// STS or SSO) stays an error.
func apiErrorResponse(err error) (*llm.UpstreamResponse, error) {
	op, ok := errors.AsType[*smithy.OperationError](err)
	if !ok || op.Service() != bedrockruntime.ServiceID {
		return nil, err
	}
	if _, nested := errors.AsType[*smithy.OperationError](op.Err); nested {
		return nil, err
	}
	re, ok := errors.AsType[*awshttp.ResponseError](op.Err)
	if !ok || re.HTTPStatusCode() == 0 {
		return nil, err
	}
	code, msg := "", err.Error()
	if ae, ok := errors.AsType[smithy.APIError](op.Err); ok {
		code, msg = ae.ErrorCode(), ae.ErrorMessage()
	}
	resp := bedrockError(re.HTTPStatusCode(), code, msg)
	if re.Response != nil {
		resp.Header = withContentType(re.Response.Header, "application/json")
		if resp.Header.Get("X-Amzn-Errortype") == "" && code != "" {
			resp.Header.Set("X-Amzn-Errortype", code)
		}
	}
	return resp, nil
}

// bedrockError is Bedrock's error as the Messages API's, with Bedrock's error code in its header.
func bedrockError(status int, code, msg string) *llm.UpstreamResponse {
	b := anthropicError(status, msg)
	h := http.Header{"Content-Type": {"application/json"}}
	if code != "" {
		h.Set("X-Amzn-Errortype", code)
	}
	return &llm.UpstreamResponse{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(b))}
}

type closeReader struct {
	io.Reader
	close func() error
}

func (c *closeReader) Close() error { return c.close() }
