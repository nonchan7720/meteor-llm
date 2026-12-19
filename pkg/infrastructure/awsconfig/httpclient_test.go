package awsconfig_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
)

// sdkBody is a request body as the AWS SDK sends it: once the SDK closes it, which it does as soon
// as the response's headers arrive, its WriteTo fails with io.EOF.
type sdkBody struct {
	mu     sync.Mutex
	r      *bytes.Reader
	closed bool
}

func (b *sdkBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, io.EOF
	}
	return b.r.Read(p)
}

func (b *sdkBody) WriteTo(w io.Writer) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, io.EOF
	}
	return b.r.WriteTo(w)
}

func (b *sdkBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

type clientFunc func(*http.Request) (*http.Response, error)

func (f clientFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// TestHTTPClientClosedBody: net/http checks a request body for bytes past its length after it has
// sent it, and closes the connection if that check fails; with the SDK's body closed by then, the
// check must end cleanly, or the response being read breaks ("use of closed network connection").
func TestHTTPClientClosedBody(t *testing.T) {
	t.Parallel()
	var sent string
	var check error
	inner := clientFunc(func(r *http.Request) (*http.Response, error) {
		if r.ContentLength != 5 {
			t.Errorf("content length %d", r.ContentLength)
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, r.ContentLength))
		sent = string(b)
		_ = r.Body.Close()
		// net/http's check for extra bytes, as it runs once the SDK has closed the body
		_, check = io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	req, _ := http.NewRequest(http.MethodPost, "http://bedrock.test", nil)
	req.Body, req.ContentLength = &sdkBody{r: bytes.NewReader([]byte("hello"))}, 5
	if _, err := awsconfig.HTTPClient(inner).Do(req); err != nil {
		t.Fatal(err)
	}
	if sent != "hello" || check != nil {
		t.Errorf("sent %q, check after close: %v", sent, check)
	}
}

// TestLoadHTTPClient: the clients built from the configuration send through such a client, so
// net/http never checks the SDK's body through its WriteTo.
func TestLoadHTTPClient(t *testing.T) {
	// with a CA bundle the SDK builds its own client; without, the configuration has none
	t.Setenv("AWS_CA_BUNDLE", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer srv.Close()
	cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1", AccessKeyID: "AK", SecretAccessKey: "SK"})
	if err != nil {
		t.Fatal(err)
	}
	body := &watchedBody{}
	body.r = bytes.NewReader([]byte("hello"))
	req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
	req.Body, req.ContentLength = body, 5
	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if body.writeTo.Load() {
		t.Error("net/http read the body through WriteTo")
	}
}

type watchedBody struct {
	sdkBody
	writeTo atomic.Bool
}

func (b *watchedBody) WriteTo(w io.Writer) (int64, error) {
	b.writeTo.Store(true)
	return b.sdkBody.WriteTo(w)
}
