package s3_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/s3"
)

type object struct {
	input *awss3.PutObjectInput
	body  string
}

type fakeS3 struct {
	mu      sync.Mutex
	objects []object
	fail    map[string]int // HTTP status to fail with, by key (once)
}

func (f *fakeS3) PutObject(_ context.Context, in *awss3.PutObjectInput, _ ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	b, _ := io.ReadAll(in.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if code, ok := f.fail[*in.Key]; ok {
		delete(f.fail, *in.Key)
		return nil, &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: code}},
			Err:      errors.New("failed"),
		}}
	}
	f.objects = append(f.objects, object{input: in, body: string(b)})
	return &awss3.PutObjectOutput{}, nil
}

func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.objects))
	for i, o := range f.objects {
		out[i] = *o.input.Key
	}
	sort.Strings(out)
	return out
}

// 2026-11-13 09:05:07.000042 local time
var start = time.Date(2026, 11, 13, 9, 5, 7, 42_000, time.Local)

func payload(id string) *callback.StandardLoggingPayload {
	return &callback.StandardLoggingPayload{
		ID:        id,
		StartTime: float64(start.UnixMicro()) / 1e6,
		Metadata:  callback.Metadata{KeyAlias: "my-key"},
	}
}

func TestUpload(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	l, err := s3.NewWithS3(callback.Settings{
		"s3_bucket_name":            "logs",
		"s3_path":                   "litellm/",
		"s3_use_key_prefix":         true,
		"s3_server_side_encryption": "aws:kms",
		"s3_sse_kms_key_id":         "kms-1",
	}, f, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_ = l.LogSuccessEvent(ctx, &callback.LogEvent{Payload: payload("chatcmpl-1")})
	_ = l.LogFailureEvent(ctx, &callback.LogEvent{Payload: payload("a/b:c")})
	if err := l.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"litellm/my-key/2026-11-13/time-09-05-07-000042_a_b_c.json",
		"litellm/my-key/2026-11-13/time-09-05-07-000042_chatcmpl-1.json",
	}
	if got := f.keys(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("keys:\n got %v\nwant %v", got, want)
	}
	o := f.objects[0]
	if *o.input.Bucket != "logs" || aws.ToString(o.input.ContentType) != "application/json" ||
		string(o.input.ServerSideEncryption) != "aws:kms" || aws.ToString(o.input.SSEKMSKeyId) != "kms-1" {
		t.Errorf("input: %+v", o.input)
	}
	if aws.ToString(o.input.ContentDisposition) == "" || aws.ToString(o.input.CacheControl) == "" {
		t.Errorf("headers: %+v", o.input)
	}
	var p callback.StandardLoggingPayload
	if err := json.Unmarshal([]byte(o.body), &p); err != nil || p.ID == "" {
		t.Errorf("body %q: %v", o.body, err)
	}
}

func TestKeyWithoutPrefixAndHourly(t *testing.T) {
	t.Parallel()
	f := &fakeS3{}
	l, err := s3.NewWithS3(callback.Settings{"s3_bucket_name": "logs", "s3_partition_granularity": "hour"}, f, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("abc")})
	_ = l.Close(t.Context())
	if got := f.keys(); len(got) != 1 || got[0] != "2026-11-13/09/time-09-05-07-000042_abc.json" {
		t.Errorf("keys: %v", got)
	}
}

func TestRetryTransient(t *testing.T) {
	t.Parallel()
	key := "2026-11-13/time-09-05-07-000042_x.json"
	f := &fakeS3{fail: map[string]int{key: http.StatusServiceUnavailable}}
	l, err := s3.NewWithS3(callback.Settings{"s3_bucket_name": "logs"}, f, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("x")})
	l.Flush(t.Context()) // 503: kept
	if len(f.keys()) != 0 {
		t.Fatal("uploaded on a failure")
	}
	l.Flush(t.Context())
	if got := f.keys(); len(got) != 1 {
		t.Fatalf("not retried: %v", got)
	}

	// a 403 is dropped
	f.fail = map[string]int{key: http.StatusForbidden}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("x")})
	l.Flush(t.Context())
	l.Flush(t.Context())
	if got := f.keys(); len(got) != 1 {
		t.Fatalf("a 403 was retried: %v", got)
	}
	_ = l.Close(t.Context())
}

func TestConfig(t *testing.T) {
	t.Parallel()
	if _, err := s3.NewWithS3(callback.Settings{}, &fakeS3{}, slog.Default()); err == nil {
		t.Error("no bucket accepted")
	}
	if _, err := s3.NewWithS3(callback.Settings{"s3_bucket_name": "b", "s3_partition_granularity": "week"}, &fakeS3{}, slog.Default()); err == nil {
		t.Error("bad granularity accepted")
	}
	l, err := s3.New(callback.Settings{"s3_bucket_name": "b", "s3_region_name": "us-east-1", "s3_endpoint_url": "http://localhost:9000",
		"s3_aws_access_key_id": "a", "s3_aws_secret_access_key": "s"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close(t.Context())
}

// s3_use_team_prefix cannot be honoured (no team alias is known): the proxy says so when it starts.
func TestTeamPrefixIsReported(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	logger := slog.New(slog.NewTextHandler(&out, nil))
	l, err := s3.NewWithS3(callback.Settings{"s3_bucket_name": "b", "s3_use_team_prefix": true}, &fakeS3{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close(t.Context())
	if !strings.Contains(out.String(), "s3_use_team_prefix") {
		t.Errorf("no warning: %q", out.String())
	}
}

// The log never quotes a credential of the endpoint, wherever it is configured.
func TestCredentialsInTheLog(t *testing.T) {
	closed := httptest.NewServer(nil)
	closed.Close()
	endpoint := strings.Replace(closed.URL, "://", "://url-user:url-pass@", 1)
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	for name, c := range map[string]struct{ setting, env string }{
		"the setting": {endpoint, ""}, "the environment": {"", endpoint},
		"no URL": {"http://url-user:url-pass/@host", ""}, "no URL in the environment": {"", "http://url-user:url-pass/@host"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AWS_ENDPOINT_URL_S3", c.env)
			var log bytes.Buffer
			l, err := s3.New(callback.Settings{
				"s3_bucket_name": "b", "s3_region_name": "us-east-1", "s3_endpoint_url": c.setting,
				"s3_aws_access_key_id": "AKID", "s3_aws_secret_access_key": "aws-secret",
			}, slog.New(slog.NewJSONHandler(&log, nil)))
			if err != nil {
				t.Fatal(err)
			}
			_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("a")})
			l.Flush(t.Context())
			got := log.String()
			if strings.Contains(got, "url-user") || strings.Contains(got, "url-pass") || strings.Contains(got, "aws-secret") || !strings.Contains(got, "upload failed") {
				t.Errorf("log %s", got)
			}
		})
	}
}

// Nor one the SDK takes from the environment, which an answer quotes.
func TestSDKCredentialsInTheLog(t *testing.T) {
	const token = "FwoG/session+token/of/the/request=="
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<Error><Code>Denied</Code><Message>no session "+r.Header.Get("X-Amz-Security-Token")+"</Message></Error>")
	}))
	defer srv.Close()
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("AWS_SESSION_TOKEN", token)
	var log bytes.Buffer
	l, err := s3.New(callback.Settings{"s3_bucket_name": "b", "s3_region_name": "us-east-1", "s3_endpoint_url": srv.URL}, slog.New(slog.NewJSONHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload("a")})
	l.Flush(t.Context())
	if got := log.String(); !strings.Contains(got, "upload failed") || !strings.Contains(got, "Denied: no session REDACTED") || strings.Contains(got, "FwoG") {
		t.Errorf("log %s", got)
	}
}
