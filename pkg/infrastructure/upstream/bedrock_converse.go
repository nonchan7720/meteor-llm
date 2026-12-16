package upstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	payload := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))

	modelID, modelRegion := BedrockConverseModel(d.UpstreamModel)
	conn, err := g.bedrockConn(ctx, d, modelRegion)
	if err != nil {
		return nil, err
	}
	// LiteLLM's converse route: aws_bedrock_runtime_endpoint, else AWS_BEDROCK_RUNTIME_ENDPOINT, else
	// api_base, else the region's
	base := cmpOr(d.AWS.RuntimeEndpoint, os.Getenv("AWS_BEDROCK_RUNTIME_ENDPOINT"), d.APIBase)
	if base == "" {
		ep, err := bedrockruntime.NewDefaultEndpointResolverV2().ResolveEndpoint(ctx, bedrockruntime.EndpointParameters{Region: aws.String(conn.cfg.Region)})
		if err != nil {
			return nil, fmt.Errorf("bedrock: endpoint of %s: %w", conn.cfg.Region, err)
		}
		base = ep.URI.String()
	}
	op := "converse"
	if stream {
		op = "converse-stream"
	}
	u := strings.TrimSuffix(base, "/") + "/model/" + escapeModelID(modelID) + "/" + op

	cancel := func() {}
	if t := d.Timeout; t > 0 {
		ctx, cancel = context.WithTimeout(ctx, t)
	}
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
		return nil, err
	}
	if !stream || resp.StatusCode != http.StatusOK {
		return &llm.UpstreamResponse{
			StatusCode: resp.StatusCode,
			Header:     resp.Header,
			Body:       &cancelOnClose{ReadCloser: resp.Body, cancel: cancel},
		}, nil
	}
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		defer func() { _ = resp.Body.Close() }()
		_ = pw.CloseWithError(writeConverseEvents(pw, resp.Body))
	}()
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     withContentType(resp.Header, "text/event-stream"),
		Body:       &closeReader{Reader: pr, close: func() error { cancel(); return pr.Close() }},
	}, nil
}

// signConverse authorizes a Converse request: a Bedrock API key (the deployment's, else
// AWS_BEARER_TOKEN_BEDROCK, as LiteLLM and the SDK) is a bearer token, sent over HTTPS alone as the
// SDK's bearer auth does (LiteLLM sends it to any endpoint), else the request is signed with the
// deployment's credentials.
func signConverse(ctx context.Context, r *http.Request, payload []byte, d llm.Deployment, cfg aws.Config) error {
	if token := cmpOr(d.APIKey, os.Getenv("AWS_BEARER_TOKEN_BEDROCK")); token != "" {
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
	sum := sha256.Sum256(payload)
	return v4.NewSigner().SignHTTP(ctx, creds, r, hex.EncodeToString(sum[:]), "bedrock", cfg.Region, time.Now())
}

// writeConverseEvents writes ConverseStream's event stream as server-sent events: an event named
// by its type with its payload, an exception as an "exception" event with its type and message.
func writeConverseEvents(w io.Writer, r io.Reader) error {
	dec := eventstream.NewDecoder()
	var buf []byte
	for {
		msg, err := dec.Decode(r, buf)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var out []byte
		switch header(msg, ":message-type") {
		case "event":
			out = fmt.Appendf(nil, "event: %s\ndata: %s\n\n", header(msg, ":event-type"), msg.Payload)
		case "exception":
			out = converseException(header(msg, ":exception-type"), exceptionMessage(msg.Payload), string(msg.Payload))
		default: // an error message
			out = converseException(header(msg, ":error-code"), header(msg, ":error-message"), header(msg, ":error-message"))
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
	}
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(ConverseException{ExceptionType: typ, Message: msg, Body: body})
	return fmt.Appendf(nil, "event: exception\ndata: %s\n\n", bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

// ConverseException is the data of the "exception" event of a ConverseStream.
type ConverseException struct {
	ExceptionType string `json:"exceptionType"`
	Message       string `json:"message"`
	// Body is the exception's payload as Bedrock sent it.
	Body string `json:"body"`
}
