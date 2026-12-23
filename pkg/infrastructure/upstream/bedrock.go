package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/auth/bearer"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/bedrockinvoke"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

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

// invokeHeaders are the headers InvokeModel is sent with besides the SDK's: the deployment's
// extra_headers, and the client's betas Bedrock serves unless those set anthropic-beta.
func invokeHeaders(modelID string, d llm.Deployment, client http.Header) map[string]string {
	betas := bedrockinvoke.HeaderBetas(modelID, client)
	if betas == "" {
		return d.ExtraHeaders
	}
	for k := range d.ExtraHeaders {
		if strings.EqualFold(k, "anthropic-beta") {
			return d.ExtraHeaders
		}
	}
	out := maps.Clone(d.ExtraHeaders)
	if out == nil {
		out = map[string]string{}
	}
	out["anthropic-beta"] = betas
	return out
}

// bedrockInvokeBody is the InvokeModel body of a Messages request, as LiteLLM makes it for the model,
// and whether the client asked for a stream. A request LiteLLM refuses is a *hook.HTTPError.
func bedrockInvokeBody(model string, body []byte, header http.Header, opts translate.RequestOptions) (out []byte, stream bool, err error) {
	var req map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil || req == nil {
		return nil, false, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "invalid JSON body: the request body must be a JSON object"}
	}
	stream = req["stream"] == true
	invoke, err := bedrockinvoke.InvokeRequest(model, req, header, opts)
	if err != nil {
		return nil, false, err
	}
	out, err = translate.Marshal(invoke)
	return out, stream, err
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
		o.HTTPClient = awsconfig.HTTPClient(g.client)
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

// runtimeEndpoint is the endpoint of the Bedrock runtime in region.
func runtimeEndpoint(ctx context.Context, region string) (string, error) {
	ep, err := bedrockruntime.NewDefaultEndpointResolverV2().ResolveEndpoint(ctx, bedrockruntime.EndpointParameters{Region: aws.String(region)})
	if err != nil {
		return "", fmt.Errorf("bedrock: endpoint of %s: %w", region, err)
	}
	return ep.URI.String(), nil
}

// invokeURL is the URL of LiteLLM's invoke route for the model (get_complete_url of its
// AmazonInvokeConfig): the model's id as it is, but an ARN's reserved characters escaped.
func invokeURL(ctx context.Context, d llm.Deployment, region, modelID string, stream bool) (string, error) {
	base := invokeEndpoint(d)
	if base == "" {
		var err error
		if base, err = runtimeEndpoint(ctx, region); err != nil {
			return "", err
		}
	}
	if strings.HasPrefix(modelID, "arn:") {
		modelID = escapeModelID(modelID)
	}
	op := "invoke"
	if stream {
		op = "invoke-with-response-stream"
	}
	return strings.TrimRight(base, "/") + "/model/" + modelID + "/" + op, nil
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
	modelID, modelRegion := BedrockModel(d.UpstreamModel)
	body, stream, err := bedrockInvokeBody(modelID, req.Body, req.Header, translate.RequestOptions{DropParams: req.DropParams})
	if err != nil {
		return nil, err
	}
	conn, err := g.bedrockConn(ctx, d, modelRegion)
	if err != nil {
		return nil, err
	}
	target, err := invokeURL(ctx, d, conn.cfg.Region, modelID, stream)
	if err != nil {
		return nil, err
	}
	resp, err := g.sendInvoke(ctx, req, conn.client, modelID, body, stream)
	if err != nil {
		return nil, &llm.SendError{URL: target, Err: llm.SafeURLError(err)}
	}
	resp.URL = target
	return resp, nil
}

// sendInvoke sends body to the model with client, for sendBedrock.
func (g *Gateway) sendInvoke(ctx context.Context, req llm.UpstreamRequest, client *bedrockruntime.Client, modelID string,
	body []byte, stream bool) (*llm.UpstreamResponse, error) {
	d := req.Deployment
	// The timeout bounds the answer's headers, then each read of the body, as LiteLLM's aiohttp
	// transport (sock_read) does.
	var idle *idleTimer
	if t := d.ReadTimeout(stream); t > 0 {
		ctx, idle = newIdleTimer(ctx, t)
	}
	cancel := idle.cancel
	timedOut := func(err error) (*llm.UpstreamResponse, error) {
		if idle.expired() {
			return nil, fmt.Errorf("bedrock: no answer within %s: %w", d.ReadTimeout(stream), context.DeadlineExceeded)
		}
		return apiErrorResponse(err)
	}
	var header http.Header
	watch := &bodyWatch{idle: idle}
	bearer := d.APIKey != "" || os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != ""
	capture := func(o *bedrockruntime.Options) {
		o.APIOptions = append(o.APIOptions, captureHeader(&header), sendExtraHeaders(invokeHeaders(modelID, d, req.Header), bearer))
		o.HTTPClient = watchedClient{inner: o.HTTPClient, watch: watch}
	}
	if !stream {
		out, err := client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
			ModelId: aws.String(modelID), Body: body,
			ContentType: aws.String("application/json"), Accept: aws.String("application/json"),
		}, capture)
		cancel()
		if err != nil {
			return timedOut(err)
		}
		return &llm.UpstreamResponse{
			StatusCode: http.StatusOK,
			Header:     withContentType(header, cmpOr(aws.ToString(out.ContentType), "application/json")),
			Provider:   header,
			Body:       io.NopCloser(bytes.NewReader(bedrockResponse(out.Body))),
		}, nil
	}
	out, err := client.InvokeModelWithResponseStream(ctx, &bedrockruntime.InvokeModelWithResponseStreamInput{
		ModelId: aws.String(modelID), Body: body,
		ContentType: aws.String("application/json"), Accept: aws.String("application/json"),
	}, capture)
	if err != nil {
		cancel()
		return timedOut(err)
	}
	events := out.GetStream()
	// As LiteLLM's proxy, a stream that fails before its first chunk is answered as a JSON error with
	// the exception's status, not as a 200 stream.
	first, ok := <-events.Events()
	if chunk, isChunk := first.(*types.ResponseStreamMemberChunk); isChunk {
		if _, err := bedrockinvoke.DecodeChunk(chunk.Value.Bytes); err != nil {
			_ = events.Close()
			cancel()
			return &llm.UpstreamResponse{
				StatusCode:   http.StatusInternalServerError,
				Header:       withContentType(header, "application/json"),
				Provider:     header,
				Body:         io.NopCloser(bytes.NewReader(anthropicError(http.StatusInternalServerError, err.Error()))),
				StreamFailed: true,
			}, nil
		}
	}
	if !ok {
		if ae, isAPI := errors.AsType[smithy.APIError](events.Err()); isAPI {
			_ = events.Close()
			cancel()
			e := bedrockStreamException(ae)
			msg, _ := e.MessageAndFields()
			return &llm.UpstreamResponse{
				StatusCode:   e.StatusCode,
				Header:       withContentType(header, "application/json"),
				Provider:     header,
				Body:         io.NopCloser(bytes.NewReader(anthropicError(e.StatusCode, msg))),
				StreamFailed: true,
				Class:        e.Class,
			}, nil
		}
	}
	relayed := newRelayedBody(cancel)
	go func() {
		defer cancel()
		defer func() { _ = events.Close() }()
		relayed.end(relayBedrockStream(first, events.Events(), events.Err, watch.failure, relayed))
	}()
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     withContentType(header, "text/event-stream"),
		Provider:   header,
		Body:       relayed,
	}, nil
}

// captureHeader keeps Bedrock's response headers (its request id, token counts, ...) in *h.
func captureHeader(h *http.Header) func(*middleware.Stack) error {
	return func(stack *middleware.Stack) error {
		return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("meteorCaptureHeader",
			func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
				out, md, err := next.HandleDeserialize(ctx, in)
				if resp, ok := out.RawResponse.(*smithyhttp.Response); ok {
					*h = providerHeader(resp.Response)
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

// bedrockResponse is InvokeModel's reply as LiteLLM returns it; a body that is not a JSON object is
// returned as Bedrock sent it.
func bedrockResponse(body []byte) []byte {
	var resp map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&resp); err != nil || resp == nil {
		return body
	}
	out, err := translate.Marshal(bedrockinvoke.InvokeResponse(resp))
	if err != nil {
		return body
	}
	return out
}

// relayBedrockStream writes the chunks of InvokeModelWithResponseStream to w as the Messages API's
// server-sent events, as LiteLLM relays them; a broken stream ends with an error event, noted on w
// first when reading the body failed. first is the stream's first event, already received (nil for
// none).
func relayBedrockStream(first types.ResponseStream, events <-chan types.ResponseStream, streamErr func() error, readFailure func() *llm.ReadError, w *relayedBody) error {
	s := bedrockinvoke.NewInvokeStream()
	// relay writes the events of a chunk; a chunk that is not a JSON object ends the stream with an
	// api_error (errStreamEnded), as LiteLLM does
	relay := func(e types.ResponseStream) error {
		chunk, ok := e.(*types.ResponseStreamMemberChunk)
		if !ok {
			return nil
		}
		data, err := bedrockinvoke.DecodeChunk(chunk.Value.Bytes)
		if err != nil {
			if _, err := w.Write(sse.Encode("error", anthropicError(http.StatusInternalServerError, err.Error()))); err != nil {
				return err
			}
			return errStreamEnded
		}
		return writeEvents(w, s.Chunk(data))
	}
	if first != nil {
		if err := relay(first); err != nil {
			return ignoreEnded(err)
		}
	}
	for e := range events {
		if err := relay(e); err != nil {
			return ignoreEnded(err)
		}
	}
	// a body that stalls or is cut short ends the stream with an error event, as LiteLLM's does
	if re := readFailure(); re != nil {
		w.fail(re)
		_, err := w.Write(sse.Encode("error", anthropicError(re.Status(), re.Error())))
		return err
	}
	if err := streamErr(); err != nil {
		status, msg := http.StatusInternalServerError, err.Error()
		if ae, ok := errors.AsType[smithy.APIError](err); ok {
			e := bedrockStreamException(ae)
			status = e.StatusCode
			msg, _ = e.MessageAndFields()
			w.fail(e)
		}
		_, err := w.Write(sse.Encode("error", anthropicError(status, msg)))
		return err
	}
	return writeEvents(w, s.Close())
}

// errStreamEnded is a stream relayBedrockStream ended with an error event.
var errStreamEnded = errors.New("bedrock: the stream ended with an error")

func ignoreEnded(err error) error {
	if errors.Is(err, errStreamEnded) {
		return nil
	}
	return err
}

// bedrockStreamException is an exception of Bedrock's event stream as LiteLLM answers it: the SDK names
// the exception's type in upper camel case, the event stream's :exception-type in lower.
func bedrockStreamException(ae smithy.APIError) *hook.HTTPError {
	code := ae.ErrorCode()
	if code != "" {
		code = strings.ToLower(code[:1]) + code[1:]
	}
	payload, _ := translate.Marshal(exceptionPayload(ae))
	return bedrockinvoke.InvokeStreamException(code, payload)
}

// streamExceptionPayload is the payload of an event stream exception, its fields in Bedrock's order:
// LiteLLM quotes the payload as Bedrock sent it, and the SDK keeps only these fields of it.
type streamExceptionPayload struct {
	Message            string  `json:"message"`
	OriginalStatusCode *int32  `json:"originalStatusCode,omitempty"`
	OriginalMessage    *string `json:"originalMessage,omitempty"`
}

func exceptionPayload(ae smithy.APIError) streamExceptionPayload {
	p := streamExceptionPayload{Message: ae.ErrorMessage()}
	if e, ok := ae.(*types.ModelStreamErrorException); ok {
		p.OriginalStatusCode, p.OriginalMessage = e.OriginalStatusCode, e.OriginalMessage
	}
	return p
}

func writeEvents(w io.Writer, events []bedrockinvoke.MessagesEvent) error {
	for _, e := range events {
		data, err := translate.Marshal(e.Data)
		if err != nil {
			return err
		}
		if _, err := w.Write(sse.Encode(e.Name, data)); err != nil {
			return err
		}
	}
	return nil
}

// anthropicError is the Messages API's error of a status, typed by LiteLLM's ANTHROPIC_ERROR_TYPE_MAP
// (a status it does not list, 503 and 422 among them, is an api_error).
func anthropicError(status int, msg string) []byte {
	typ := "api_error"
	switch status {
	case http.StatusBadRequest:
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
	case 529:
		typ = "overloaded_error"
	}
	b, _ := translate.Marshal(errorBody{Type: "error", Error: errorDetail{Type: typ, Message: msg}})
	return b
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
// headers; an error that is not Bedrock's answer (the network, a deadline, an answer that broke off,
// getting credentials from STS or SSO) stays an error.
func apiErrorResponse(err error) (*llm.UpstreamResponse, error) {
	if _, ok := errors.AsType[*llm.ReadError](err); ok {
		return nil, err
	}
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
		resp.Provider = providerHeader(re.Response.Response)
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

// relayedBody is the body of a Bedrock stream relayed as server-sent events (llm.RelayedBody): the
// relay writes the events as it reads the provider's, and notes a failure reading them (fail) before
// the event that reports it.
type relayedBody struct {
	r *io.PipeReader
	w *io.PipeWriter
	// cancel stops reading the provider's stream
	cancel func()
	// read is how many bytes of the events were read, written how many the relay wrote
	read    atomic.Int64
	written int64
	failed  atomic.Pointer[relayFailure]
}

// relayFailure is a failure of the provider's stream, reported by the events after the first at bytes.
type relayFailure struct {
	err error
	at  int64
}

func newRelayedBody(cancel func()) *relayedBody {
	r, w := io.Pipe()
	return &relayedBody{r: r, w: w, cancel: cancel}
}

// Write writes events; it is the relay's alone.
func (b *relayedBody) Write(p []byte) (int, error) {
	n, err := b.w.Write(p)
	b.written += int64(n)
	return n, err
}

// fail notes that the provider's stream failed with err (nil for no failure): the events written next
// report it.
func (b *relayedBody) fail(err error) {
	if err != nil {
		b.failed.Store(&relayFailure{err: err, at: b.written})
	}
}

// end ends the events with err (nil for their end).
func (b *relayedBody) end(err error) { _ = b.w.CloseWithError(err) }

func (b *relayedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func (b *relayedBody) Close() error {
	b.cancel()
	return b.r.Close()
}

// Failure is the failure of the provider's stream once the event that reports it was read: a reader
// that stopped at an earlier event was not answered with it.
func (b *relayedBody) Failure() error {
	f := b.failed.Load()
	if f == nil || b.read.Load() <= f.at {
		return nil
	}
	return f.err
}
