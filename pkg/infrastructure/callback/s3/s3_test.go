package s3_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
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

// TestLongNames: a name S3 has no room for, as an id of the client's can make it, is cut and followed by its
// digest, and the prefixes too when that is not enough, as LiteLLM's get_s3_object_key names it.
func TestLongNames(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ path, id, want string }{
		{"logs", strings.Repeat("x", 256),
			"logs/team/2026-11-13/time-09-05-07-000042_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx_e0013937c5a416612383e196442bbe9f2cca96d81d0065830fd3e6832de3b0f4.json"},
		{"logs", strings.Repeat("/", 200) + strings.Repeat("é", 28),
			"logs/team/2026-11-13/time-09-05-07-000042_____________________________________________58dcad76f3b4e0d0b6567aeb3e0a470cdad5822892a4b7a3f74650bed7b1f6f5.json"},
		{strings.Repeat("p", 400), strings.Repeat("é", 130),
			strings.Repeat("p", 400) + "/team/2026-11-13/time-09-05-07-000042_ééééééééééééééééééééé_6a3e4a7873fcba75e88d2b7a614936816fb851112f3dfd0e094c68904ab46026.json"},
		{strings.Repeat("é", 480), "abc",
			strings.Repeat("é", 480) + "/team/2026-11-13/time-09-05-07-000042_abc.json"},
		{strings.Repeat("q", 980), strings.Repeat("x", 10),
			strings.Repeat("q", 926) + "/27c45eed81d8a39b/2026-11-13/cb79a144b646d3bef4203d561a32f27cd392bb28e01251263ba337cfb75dd6e0.json"},
		{strings.Repeat("r", 1100), strings.Repeat("x", 300),
			strings.Repeat("r", 926) + "/b62541aef6dbe871/2026-11-13/fac6e5d13a11cc8d6d04672cbc72945379f4ece60767fdc0248016a37538fb2d.json"},
	} {
		if got := s3.ObjectKey(tt.path, []string{"team"}, start, tt.id, false); got != tt.want {
			t.Errorf("key\n got %s\nwant %s", got, tt.want)
		}
	}
	f := &fakeS3{}
	l, err := s3.NewWithS3(callback.Settings{"s3_bucket_name": "logs"}, f, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload(strings.Repeat("é", 600))})
	_ = l.Close(t.Context())
	want := `inline; filename="time-2026-11-13T09-05-07-000042_éééééééééééééééé_68d1b2477aa742d9f24b4e5c472d37bbafb9c1b7c327b4b55a8125a4d1bc4e08.json"`
	if got := aws.ToString(f.objects[0].input.ContentDisposition); got != want {
		t.Errorf("content disposition\n got %s\nwant %s", got, want)
	}
}
