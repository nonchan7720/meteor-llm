package upstream

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// converseRoutes are the routing prefixes LiteLLM's converse handler takes off a model (the first
// that matches), and converseSpecs the nova specs after a region path.
var (
	converseRoutes = []string{"bedrock/converse/", "bedrock/", "converse/"}
	converseSpecs  = []string{"nova-2/", "nova/"}
)

// BedrockConverseModel is the model id Converse takes for a deployment's model, and the region the
// model names (as a <region>/<model-id> path, or in an ARN), as LiteLLM's converse handler.
func BedrockConverseModel(model string) (id, region string) {
	for _, p := range converseRoutes {
		if rest, ok := strings.CutPrefix(model, p); ok {
			model = rest
			break
		}
	}
	if r, rest, ok := strings.Cut(model, "/"); ok && awsRegion.MatchString(r) {
		region, model = r, rest
	}
	for _, p := range converseSpecs {
		if rest, ok := strings.CutPrefix(model, p); ok {
			model = rest
			break
		}
	}
	if region == "" && strings.Contains(model, "arn:") {
		if parts := strings.Split(model, ":"); len(parts) > 3 && awsRegion.MatchString(parts[3]) {
			region = parts[3]
		}
	}
	return model, region
}

// escapeModelID escapes every reserved character of a model id, as Python's quote(id, safe="").
func escapeModelID(id string) string {
	return strings.ReplaceAll(url.QueryEscape(id), "+", "%20")
}

// sendConverse sends a Converse request (llm.BedrockConversePath) to the model's converse, or
// converse-stream whose events are written back as server-sent events named by their type. The
// body goes as it is, but its model (the URL names it) and stream.
func (g *Gateway) sendConverse(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	d := req.Deployment
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(req.Body))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body == nil {
		return nil, fmt.Errorf("bedrock: the Converse request is not a JSON object: %v", err)
	}
	stream, _ := body["stream"].(bool)
	delete(body, "stream")
	delete(body, "model")
	payload, err := translate.Marshal(body)
	if err != nil {
		return nil, err
	}

	modelID, modelRegion := BedrockConverseModel(d.UpstreamModel)
	conn, err := g.bedrockConn(ctx, d, modelRegion)
	if err != nil {
		return nil, err
	}
	// LiteLLM's converse route: aws_bedrock_runtime_endpoint, else AWS_BEDROCK_RUNTIME_ENDPOINT, else
	// api_base, else the region's
	base := cmpOr(d.AWS.RuntimeEndpoint, os.Getenv("AWS_BEDROCK_RUNTIME_ENDPOINT"), d.APIBase)
	if base == "" {
		if base, err = runtimeEndpoint(ctx, conn.cfg.Region); err != nil {
			return nil, err
		}
	}
	op := "converse"
	if stream {
		op = "converse-stream"
	}
	u := converseBase(base) + "/model/" + escapeModelID(modelID) + "/" + op

	// The timeout bounds the answer's headers, then each read of the body, as LiteLLM's aiohttp
	// transport (sock_read) does.
	var idle *idleTimer
	if t := d.ReadTimeout(stream); t > 0 {
		ctx, idle = newIdleTimer(ctx, t)
	}
	cancel := idle.cancel
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := signConverse(ctx, httpReq, payload, d, conn.cfg); err != nil {
		cancel()
		return nil, err
	}
	resp, err := g.client.Do(httpReq)
	if err != nil {
		cancel()
		if idle.expired() {
			err = fmt.Errorf("bedrock: no answer within %s: %w", d.ReadTimeout(stream), context.DeadlineExceeded)
		}
		return nil, &llm.SendError{URL: u, Err: err}
	}
	if !stream || resp.StatusCode != http.StatusOK {
		return &llm.UpstreamResponse{
			StatusCode: resp.StatusCode,
			Header:     resp.Header,
			Provider:   providerHeader(resp),
			Body:       newReadErrorBody(resp.Body, idle),
			URL:        u,
		}, nil
	}
	relayed := newRelayedBody(cancel)
	go func() {
		defer cancel()
		defer func() { _ = resp.Body.Close() }()
		relayed.end(writeConverseEvents(ctx, relayed, resp, idle))
	}()
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     withContentType(resp.Header, "text/event-stream"),
		Provider:   providerHeader(resp),
		Body:       relayed,
		URL:        u,
	}, nil
}

// converseRouteSuffixes are the OpenAI routes of bedrock-runtime LiteLLM drops from the end of a
// Converse endpoint (BEDROCK_RUNTIME_OPENAI_CHAT_ROUTE_SUFFIXES, ..._RESPONSES_..., "/openai/v1"), the
// first that matches.
var converseRouteSuffixes = []string{
	"/openai/v1/chat/completions", "/v1/chat/completions", "/chat/completions",
	"/openai/v1/responses", "/v1/responses", "/responses",
	"/openai/v1",
}

// converseBase is the endpoint the model's route is joined to: without its trailing slashes and
// without the OpenAI route it ends with (strip_bedrock_runtime_route_suffix, join_api_base).
func converseBase(endpoint string) string {
	base := strings.TrimRight(endpoint, "/")
	for _, suffix := range converseRouteSuffixes {
		if trimmed, ok := strings.CutSuffix(base, suffix); ok {
			return strings.TrimRight(trimmed, "/")
		}
	}
	return base
}

// signConverse authorizes a Converse request: a Bedrock API key (the deployment's, else
// AWS_BEARER_TOKEN_BEDROCK, as LiteLLM and the SDK) is a bearer token, sent over HTTPS alone as the
// SDK's bearer auth does (LiteLLM sends it to any endpoint), else the request is signed with the
// deployment's credentials. The deployment's extra_headers go with it (extraHeaders).
func signConverse(ctx context.Context, r *http.Request, payload []byte, d llm.Deployment, cfg aws.Config) error {
	token := cmpOr(d.APIKey, os.Getenv("AWS_BEARER_TOKEN_BEDROCK"))
	signed, after := extraHeaders(d.ExtraHeaders, token != "")
	defer maps.Copy(r.Header, after)
	if token != "" {
		if r.URL.Scheme != "https" {
			return fmt.Errorf("bedrock: %s: a Bedrock API key is sent over HTTPS only, not to %s", d.ID, r.URL.Redacted())
		}
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
	if cfg.Credentials == nil {
		return fmt.Errorf("bedrock: no AWS credentials for %s", d.ID)
	}
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("bedrock: AWS credentials of %s: %w", d.ID, err)
	}
	maps.Copy(r.Header, signed)
	sum := sha256.Sum256(payload)
	return v4.NewSigner().SignHTTP(ctx, creds, r, hex.EncodeToString(sum[:]), "bedrock", cfg.Region, time.Now())
}

// converseEventTypes are the types of the events LiteLLM knows in a stream (the ones of botocore's shapes:
// get_bedrock_stream_event_statuses).
var converseEventTypes = map[string]bool{
	"messageStart": true, "contentBlockStart": true, "contentBlockDelta": true, "contentBlockStop": true, "messageStop": true,
	"metadata": true, "chunk": true, "internalServerException": true, "modelStreamErrorException": true,
	"validationException": true, "throttlingException": true, "serviceUnavailableException": true, "modelTimeoutException": true,
}

// writeConverseEvents writes ConverseStream's event stream as server-sent events: an event named
// by its type with its payload, an exception (or an error message) as an "exception" event with its
// type and message. An event without a payload is skipped, as by LiteLLM's decoder. A body that breaks ends with a "broken" event (converse.BrokenStream) saying how,
// the end LiteLLM's stream raises an error for; a client that went away ends it with ctx's error.
// A connection that broke or timed out is noted on w first, as the failure reading the body.
func writeConverseEvents(ctx context.Context, w *relayedBody, resp *http.Response, idle *idleTimer) error {
	body := &tallyReader{r: resp.Body, idle: idle}
	dec := eventstream.NewDecoder()
	events, decoded := 0, int64(0)
	known, unknown := false, map[string]bool{}
	for {
		msg, err := dec.Decode(body, nil)
		if err != nil {
			if ctx.Err() != nil && !idle.expired() {
				return ctx.Err()
			}
			b := brokenConverse(err, body, idle, events, decoded)
			if !known && events > 0 && (b == nil || b.Reason == converse.BrokenUndecoded) {
				b = &converse.BrokenStream{Reason: converse.BrokenUnknown, Events: events, Received: body.n, Types: slices.Sorted(maps.Keys(unknown))}
			}
			if b == nil {
				return nil
			}
			b.ContentType, b.RequestID = optionalHeader(resp.Header, "Content-Type"), optionalHeader(resp.Header, "X-Amzn-Requestid")
			b.Chunked = slices.Contains(resp.TransferEncoding, "chunked")
			data, _ := translate.Marshal(b)
			w.fail(readFailure(b, body, idle))
			_, err := fmt.Fprintf(w, "event: broken\ndata: %s\n\n", data)
			return err
		}
		events, decoded = events+1, body.n
		var out []byte
		switch header(msg, ":message-type") {
		case "event":
			typ := header(msg, ":event-type")
			if converseEventTypes[typ] {
				known = true
			} else {
				unknown[cmp.Or(typ, "<missing>")] = true
			}
			if len(msg.Payload) == 0 {
				continue
			}
			out = sse.Encode(typ, msg.Payload)
		case "exception":
			known = true
			out = converseException(header(msg, ":exception-type"), exceptionMessage(msg.Payload), string(msg.Payload))
		default:
			// an error message: botocore answers it with status 400 and no error code (it reads
			// :exception-type alone), LiteLLM then with its payload as the message
			known = true
			out = converseException("", exceptionMessage(msg.Payload), string(msg.Payload))
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
	}
}

// readFailure is the failure reading the body of a stream that broke as b says: one whose connection
// broke or timed out (what httpx raises as ReadError, ReadTimeout), nil for another end.
func readFailure(b *converse.BrokenStream, body *tallyReader, idle *idleTimer) error {
	switch b.Reason {
	case converse.BrokenTimeout:
		return &llm.ReadError{Kind: llm.ReadTimeout, Timeout: idle.timeout, Err: context.DeadlineExceeded}
	case converse.BrokenIncomplete:
		return &llm.ReadError{Kind: llm.ReadIncomplete, Err: body.err}
	case converse.BrokenConnection:
		return &llm.ReadError{Kind: llm.ReadFailed, Err: body.err}
	}
	return nil
}

// brokenConverse is how the body broke when decoding its next event failed with err, nil when it
// just ended after its events.
func brokenConverse(err error, body *tallyReader, idle *idleTimer, events int, decoded int64) *converse.BrokenStream {
	b := &converse.BrokenStream{Events: events, Received: body.n}
	switch {
	case idle.expired():
		b.Reason = converse.BrokenTimeout
	case errors.Is(body.err, io.ErrUnexpectedEOF):
		b.Reason = converse.BrokenIncomplete
	case body.err != nil:
		b.Reason, b.Error = converse.BrokenConnection, body.err.Error()
	case errors.As(err, new(eventstream.ChecksumError)):
		b.Reason, b.ParserError = converse.BrokenUndecodable, "ChecksumMismatch"
	case errors.As(err, new(eventstream.LengthError)):
		b.Reason, b.ParserError = converse.BrokenUndecodable, lengthParserError(err)
	case body.n > decoded:
		// the body ended inside an event: the decoder may see that as an end, botocore waits for
		// the rest
		b.Reason, b.Undecoded = converse.BrokenUndecoded, body.n-decoded
	case errors.Is(err, io.EOF) && events > 0:
		return nil
	case errors.Is(err, io.EOF):
		b.Reason = converse.BrokenNoEvents
	default:
		b.Reason, b.ParserError = converse.BrokenUndecodable, "ParserError"
	}
	return b
}

// lengthParserError is botocore's ParserError class of a length the decoder refuses.
func lengthParserError(err error) string {
	var le eventstream.LengthError
	errors.As(err, &le)
	switch {
	case strings.Contains(le.Part, "headers"):
		return "InvalidHeadersLength"
	case strings.Contains(le.Part, "payload"):
		return "InvalidPayloadLength"
	}
	return "ParserError"
}

func optionalHeader(h http.Header, name string) *string {
	if v, ok := h[http.CanonicalHeaderKey(name)]; ok && len(v) > 0 {
		return &v[0]
	}
	return nil
}

func header(m eventstream.Message, name string) string {
	if v := m.Headers.Get(name); v != nil {
		return v.String()
	}
	return ""
}

func exceptionMessage(payload []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(payload, &e) == nil && e.Message != "" {
		return e.Message
	}
	return string(payload)
}

// converseException is the server-sent event of an exception in a ConverseStream.
func converseException(typ, msg, body string) []byte {
	data, _ := translate.Marshal(ConverseException{ExceptionType: typ, Message: msg, Body: body})
	return fmt.Appendf(nil, "event: exception\ndata: %s\n\n", data)
}

// ConverseException is the data of the "exception" event of a ConverseStream.
type ConverseException struct {
	ExceptionType string `json:"exceptionType"`
	Message       string `json:"message"`
	// Body is the exception's payload as Bedrock sent it.
	Body string `json:"body"`
}
