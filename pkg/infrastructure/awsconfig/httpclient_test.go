package awsconfig_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"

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

// setenv sets the test's own shared files and no credentials in the environment.
func setenv(t *testing.T, config string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"AWS_CONFIG_FILE": file, "AWS_SHARED_CREDENTIALS_FILE": file + ".none", "AWS_PROFILE": "", "AWS_MAX_ATTEMPTS": "1",
		"AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "", "AWS_SESSION_TOKEN": "", "AWS_BEARER_TOKEN_BEDROCK": "", "AWS_EC2_METADATA_DISABLED": "true",
	} {
		t.Setenv(k, v)
	}
}

// quoting refuses every call, quoting its headers, but gives the credentials of a role with the token.
func quoting(t *testing.T, token string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("X-Amz-Security-Token") == "" && r.FormValue("Action") == "AssumeRole" {
			_, _ = fmt.Fprintf(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>AKROLE</AccessKeyId><SecretAccessKey>role-secret</SecretAccessKey>
				<SessionToken>%s</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`, token)
			return
		}
		sent := fmt.Sprintf("refused: %stoken %s, authorization %s", r.URL.Query().Get("x-id"), r.Header.Get("X-Amz-Security-Token"), r.Header.Get("Authorization"))
		w.Header().Set("X-Amzn-Requestid", r.Header.Get("X-Amz-Security-Token"))
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-amz-json") || strings.HasSuffix(r.URL.Path, "/apply") {
			w.WriteHeader(http.StatusForbidden)
			quoted, _ := json.Marshal(sent)
			_, _ = fmt.Fprintf(w, `{"__type":"Refused","message":%s}`, strings.ReplaceAll(string(quoted), "/", `\/`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		sent = strings.NewReplacer("/", "&#x2F;", "+", "&#43;").Replace(sent)
		_, _ = fmt.Fprintf(w, `<ErrorResponse><Error><Code>Refused</Code><Message>%[1]s</Message></Error><Code>Refused</Code><Message>%[1]s</Message></ErrorResponse>`, sent)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const token = "FwoG/session+token/of/the/request=="

// The errors of a call quote no credential it was sent with, wherever the SDK found it.
func TestErrorsHideCredentials(t *testing.T) {
	for name, tt := range map[string]struct {
		config string
		env    map[string]string
		creds  awsconfig.Credentials
		role   string // the token of the assumed role
	}{
		"the settings":    {creds: awsconfig.Credentials{AccessKeyID: "AK", SecretAccessKey: "SK", SessionToken: token}},
		"the environment": {env: map[string]string{"AWS_ACCESS_KEY_ID": "AK", "AWS_SECRET_ACCESS_KEY": "SK", "AWS_SESSION_TOKEN": token}},
		"a profile":       {config: "[default]\naws_access_key_id = AK\naws_secret_access_key = SK\naws_session_token = " + token + "\n"},
		"a role":          {creds: awsconfig.Credentials{AccessKeyID: "AK", SecretAccessKey: "SK", RoleName: "arn:aws:iam::1:role/r"}, role: token},
		"a refused role":  {creds: awsconfig.Credentials{AccessKeyID: "AK", SecretAccessKey: "SK", SessionToken: token, RoleName: "arn:aws:iam::1:role/r"}},
		"a refused role of a profile": {config: "[default]\nrole_arn = arn:aws:iam::1:role/r\nsource_profile = base\n" +
			"[profile base]\naws_access_key_id = AK\naws_secret_access_key = SK\naws_session_token = " + token + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			setenv(t, tt.config)
			endpoint := quoting(t, tt.role)
			t.Setenv("AWS_ENDPOINT_URL", endpoint)
			t.Setenv("AWS_ENDPOINT_URL_STS", endpoint)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			tt.creds.Region = "us-east-1"
			cfg, err := awsconfig.FromCredentials(t.Context(), tt.creds)
			if err != nil {
				t.Fatal(err)
			}
			_, s3Err := s3.NewFromConfig(cfg).PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String("b"), Key: aws.String("k")})
			_, sqsErr := sqs.NewFromConfig(cfg).ReceiveMessage(t.Context(), &sqs.ReceiveMessageInput{QueueUrl: aws.String("https://sqs/q")})
			_, bedrockErr := bedrockruntime.NewFromConfig(cfg).ApplyGuardrail(t.Context(), &bedrockruntime.ApplyGuardrailInput{
				GuardrailIdentifier: aws.String("g"), GuardrailVersion: aws.String("1"), Source: "INPUT", Content: []types.GuardrailContentBlock{},
			})
			for service, err := range map[string]error{"s3": s3Err, "sqs": sqsErr, "bedrock": bedrockErr} {
				operation := ""
				if service == "s3" && !strings.Contains(name, "refused role") {
					operation = "PutObject" // no secret
				}
				var answer smithy.APIError
				if !errors.As(err, &answer) || !strings.HasPrefix(answer.ErrorMessage(), "refused: "+operation+"token REDACTED, authorization AWS4-HMAC-SHA256") {
					t.Errorf("%s: %v", service, err)
					continue
				}
				if text := err.Error() + answer.ErrorMessage(); strings.Contains(text, "FwoG") || !strings.HasSuffix(answer.ErrorMessage(), "Signature=REDACTED") {
					t.Errorf("%s: %s", service, text)
				}
				if re, ok := errors.AsType[*awshttp.ResponseError](err); !ok || re.HTTPStatusCode() != http.StatusForbidden {
					t.Errorf("%s: %v", service, err)
				}
			}
		})
	}
}

// So does the error of a Bedrock API key.
func TestErrorsHideBearerToken(t *testing.T) {
	setenv(t, "")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "bedrock-api-key")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `{"message":"wrong key %s"}`, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		o.BaseEndpoint, o.HTTPClient = aws.String(srv.URL), awsconfig.HTTPClient(srv.Client())
	}).InvokeModel(t.Context(), &bedrockruntime.InvokeModelInput{ModelId: aws.String("m")})
	if err == nil || !strings.HasSuffix(err.Error(), "wrong key REDACTED") {
		t.Error(err)
	}
}

// The headers of an error are passed on before its body arrives: the time to wait for each is counted by itself.
func TestErrorIsNotAwaited(t *testing.T) {
	setenv(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	answered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.(http.Flusher).Flush()
		select {
		case <-answered:
		case <-ctx.Done():
		}
		_, _ = fmt.Fprintf(w, `{"message":"refused with %s"}`, r.Header.Get("X-Amz-Security-Token"))
	}))
	defer srv.Close()
	cfg, err := awsconfig.FromCredentials(ctx, awsconfig.Credentials{Region: "us-east-1", AccessKeyID: "AK", SecretAccessKey: "SK", SessionToken: token})
	if err != nil {
		t.Fatal(err)
	}
	inner := cfg.HTTPClient
	_, err = bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		o.BaseEndpoint = aws.String(srv.URL)
		o.HTTPClient = clientFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := inner.Do(r)
			if ctx.Err() != nil {
				t.Error("the answer came only with its body")
			}
			close(answered)
			return resp, err
		})
	}).InvokeModel(ctx, &bedrockruntime.InvokeModelInput{ModelId: aws.String("m")})
	if err == nil || !strings.HasSuffix(err.Error(), "refused with REDACTED") {
		t.Error(err)
	}
}

// The error of a configuration that cannot be loaded, which the start prints, quotes no part of a URL in it.
func TestLoadErrorHidesCredentials(t *testing.T) {
	setenv(t, "")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "http://u:hunter2%zz@h/")
	if _, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Error(err)
	}
}

// Nor do they quote an endpoint's.
func TestErrorsHideEndpoint(t *testing.T) {
	setenv(t, "")
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://u:hunter2@127.0.0.1:1/login?sig=hunter2")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer redirecting.Close()
	for _, endpoint := range []string{
		"https://u:hun/ter2@h", "https://u:hunter2%zz@h", "https://u:hunter2@127.0.0.1:1/?token=hunter2", "https:/u:hunter2@h",
		"u:hunter2@h:1", "https://127.0.0.1:hunter2/", redirecting.URL,
	} {
		cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1", AccessKeyID: "AK", SecretAccessKey: "SK"})
		if err != nil {
			t.Fatal(err)
		}
		cfg.BaseEndpoint = aws.String(endpoint)
		_, s3Err := s3.NewFromConfig(cfg).PutObject(t.Context(), &s3.PutObjectInput{Bucket: aws.String("b"), Key: aws.String("k")})
		_, sqsErr := sqs.NewFromConfig(cfg).ReceiveMessage(t.Context(), &sqs.ReceiveMessageInput{QueueUrl: aws.String("https://sqs/q")})
		for _, err := range []error{s3Err, sqsErr} {
			if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "ter2") {
				t.Errorf("%s: %v", endpoint, err)
			}
		}
	}
}

// What a credential_process prints holds the credentials, also when it cannot be read.
func TestErrorsHideProcessOutput(t *testing.T) {
	process := filepath.Join(t.TempDir(), "process.sh")
	if err := os.WriteFile(process, []byte("#!/bin/sh\necho '{\"Version\": 1, \"SecretAccessKey\": \"hunter2\", \"AccessKeyId\": 7}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	setenv(t, "[default]\ncredential_process = "+process+"\n")
	cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	_, direct := cfg.Credentials.Retrieve(t.Context())
	_, call := s3.NewFromConfig(cfg).ListBuckets(t.Context(), nil)
	for _, err := range []error{direct, call} {
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "parse failed of process output") {
			t.Error(err)
		}
	}
}
