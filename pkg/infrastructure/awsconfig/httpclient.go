package awsconfig

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redact"
)

// HTTPClient is c for the AWS SDK. The SDK closes a request's body as soon as the response's
// headers arrive, and the body's WriteTo then fails with io.EOF; net/http may still be checking the
// body for bytes past its length then, through WriteTo when the body has one, and it closes the
// connection on that failure, breaking the response being read ("use of closed network
// connection"). Through c the body has no WriteTo, so the check reads it, and a closed body ends it
// cleanly. A nil c is the SDK's default client.
func HTTPClient(c aws.HTTPClient) aws.HTTPClient {
	if c == nil {
		c = awshttp.NewBuildableClient()
	}
	return sdkClient{c}
}

type sdkClient struct{ aws.HTTPClient }

func (c sdkClient) Do(r *http.Request) (*http.Response, error) {
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = readCloser{r.Body}
	}
	resp, err := c.HTTPClient.Do(r)
	maskSending(err)
	return resp, err
}

// readCloser hides every method of a body but Read and Close.
type readCloser struct{ io.ReadCloser }

// The credentials of a call to AWS come from the environment, a profile or a role as often as from the
// config, and change while the proxy runs. AWS quotes the request it refuses (the signature's canonical
// request holds the session token), and its errors are logged, so what a request was sent with is masked
// in its answer, before the SDK reads it.

// sentWith are the credentials of a request, in its headers and its URL.
func sentWith(r *http.Request) redact.Endpoint {
	sent := []string{
		r.Header.Get("X-Amz-Security-Token"), r.Header.Get("X-Amz-S3session-Token"), r.Header.Get("X-Amz-Sso_bearer_token"),
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "AWS4-") {
		// the scope and the names of the headers, which tell why a request is refused, are no secret
		_, signature, _ := strings.Cut(auth, "Signature=")
		sent = append(sent, signature)
	} else {
		sent = append(sent, auth)
	}
	// the SDK names the operation in the query (x-id=PutObject)
	u := *r.URL
	q := u.Query()
	q.Del("x-id")
	u.RawQuery = q.Encode()
	return redact.New(u.String(), sent...)
}

// maskSending masks the credentials in the URL that err, of sending a request, names.
func maskSending(err error) {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		ue.URL = redact.New(ue.URL).URL()
		ue.Err = maskError(ue.Err)
	}
}

// maskAnswer masks the credentials r was sent with in resp, unless it is a success. It reads the whole body.
func maskAnswer(r *http.Request, resp *http.Response) {
	if resp == nil || resp.StatusCode < http.StatusMultipleChoices {
		return
	}
	sent := sentWith(r)
	for _, vs := range resp.Header {
		for i := range vs {
			vs[i] = sent.Mask(vs[i], false)
		}
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	masked := io.Reader(strings.NewReader(sent.Mask(string(body), err != nil)))
	if err != nil {
		masked = io.MultiReader(masked, failingReader{err})
	}
	resp.Body = io.NopCloser(masked)
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// maskAPICalls sets a client up to mask the errors of its calls, also those the SDK makes to get credentials (STS, SSO).
// An answer is masked here, not in HTTPClient, as whoever wraps that one may time each read of the body.
func maskAPICalls(stack *middleware.Stack) error {
	err := stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("meteorMaskAnswer",
		func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
			out, md, err := next.HandleDeserialize(ctx, in)
			req, isRequest := in.Request.(*smithyhttp.Request)
			resp, isResponse := out.RawResponse.(*smithyhttp.Response)
			maskSending(err)
			if isRequest && isResponse {
				maskAnswer(req.Request, resp.Response)
			}
			return out, md, err
		}), middleware.After)
	return cmp.Or(err, stack.Initialize.Add(middleware.InitializeMiddlewareFunc("meteorMaskError",
		func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
			out, md, err := next.HandleInitialize(ctx, in)
			return out, md, maskError(err)
		}), middleware.Before))
}

// maskedError is an error whose text quoted a credential.
type maskedError struct {
	err  error
	text string
}

func (e *maskedError) Error() string { return e.text }
func (e *maskedError) Unwrap() error { return e.err }

// quotes are what the SDK quotes whole: an endpoint that is not a valid URL, which may hold credentials
// anywhere, and what a credential_process printed.
var quotes = regexp.MustCompile("(?s)(Failed to parse uri: |parse failed of process output: ).*|(Custom endpoint )`.*` ")

// maskError is err without the credentials the SDK or net/http quote in its text; nil stays nil.
func maskError(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	masked := redact.New("").Text(quotes.ReplaceAllString(text, "${1}${2}REDACTED "))
	if masked = strings.TrimSpace(masked); masked == text {
		return err
	}
	return &maskedError{err, masked}
}

// maskedCredentials are credentials whose errors quote none.
type maskedCredentials struct{ aws.CredentialsProvider }

func (c maskedCredentials) Retrieve(ctx context.Context) (aws.Credentials, error) {
	creds, err := c.CredentialsProvider.Retrieve(ctx)
	return creds, maskError(err)
}
