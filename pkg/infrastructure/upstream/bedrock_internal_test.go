package upstream

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func responseError(status int, code string) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status, Header: http.Header{}}},
		Err:      &smithy.GenericAPIError{Code: code, Message: code + " message"},
	}}
}

// TestAPIErrorResponse: Bedrock's own answer is the provider's response; a failure to get
// credentials (an STS answer, say) is not Bedrock's and stays an error.
func TestAPIErrorResponse(t *testing.T) {
	t.Parallel()
	bedrock := &smithy.OperationError{ServiceID: "Bedrock Runtime", OperationName: "InvokeModel", Err: responseError(http.StatusBadRequest, "ValidationException")}
	resp, err := apiErrorResponse(bedrock)
	if err != nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		t.Errorf("Bedrock's error: %v, %v", resp, err)
	}
	sts := &smithy.OperationError{ServiceID: "Bedrock Runtime", OperationName: "InvokeModel", Err: fmt.Errorf("get identity: %w",
		fmt.Errorf("failed to refresh cached credentials, %w", &smithy.OperationError{ServiceID: "STS", OperationName: "AssumeRole", Err: responseError(http.StatusForbidden, "AccessDenied")}))}
	if resp, err := apiErrorResponse(sts); resp != nil || err == nil {
		t.Errorf("STS's error as Bedrock's: %v", resp)
	}
	// the SDK gives an answer whose body broke off as an error of status 200
	broken := &smithy.OperationError{ServiceID: "Bedrock Runtime", OperationName: "InvokeModel", Err: &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}},
		Err:      &smithy.DeserializationError{Err: &llm.ReadError{Kind: llm.ReadIncomplete, Err: io.ErrUnexpectedEOF}},
	}}}
	if resp, err := apiErrorResponse(broken); resp != nil || err == nil {
		t.Errorf("an answer that broke off as Bedrock's error: %v", resp)
	}
}

// TestBedrockExceptionPayload: an exception of the event stream is answered with every field of its
// payload, quoted whole, and LiteLLM's error type of the mapped status.
func TestBedrockExceptionPayload(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err        smithy.APIError
		status     int
		msg, etype string
	}{
		{&types.ModelStreamErrorException{Message: aws.String("x"), OriginalStatusCode: aws.Int32(500), OriginalMessage: aws.String("boom")},
			424, `Bedrock ended the stream with modelStreamErrorException: {"message":"x","originalStatusCode":500,"originalMessage":"boom"}`, "api_error"},
		{&types.ServiceUnavailableException{Message: aws.String("down")}, 503, `Bedrock ended the stream with serviceUnavailableException: {"message":"down"}`, "api_error"},
		{&types.ThrottlingException{Message: aws.String("slow")}, 429, `Bedrock ended the stream with throttlingException: {"message":"slow"}`, "rate_limit_error"},
	} {
		e := bedrockStreamException(tt.err)
		msg, _ := e.MessageAndFields()
		if e.StatusCode != tt.status || msg != tt.msg {
			t.Errorf("%T: %d %q, want %d %q", tt.err, e.StatusCode, msg, tt.status, tt.msg)
		}
		var body struct {
			Error struct{ Type string } `json:"error"`
		}
		if err := json.Unmarshal(anthropicError(e.StatusCode, msg), &body); err != nil || body.Error.Type != tt.etype {
			t.Errorf("%T: error type %q, want %q", tt.err, body.Error.Type, tt.etype)
		}
	}
}

// TestRelayedBodyFailure: a relayed stream reports how reading the provider's body failed once
// the event that says so was read, not before: a stream cut at an earlier event did not end with it.
func TestRelayedBodyFailure(t *testing.T) {
	t.Parallel()
	b := newRelayedBody(func() {})
	re := &llm.ReadError{Kind: llm.ReadIncomplete}
	go func() {
		_, _ = b.Write([]byte("event: a\ndata: {}\n\n"))
		b.fail(re)
		_, _ = b.Write([]byte("event: error\ndata: {}\n\n"))
		b.end(nil)
	}()
	buf := make([]byte, 64)
	if n, err := b.Read(buf); err != nil || string(buf[:n]) != "event: a\ndata: {}\n\n" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
	if got := b.Failure(); got != nil {
		t.Errorf("before the event that reports it: %v", got)
	}
	if _, err := io.ReadAll(b); err != nil {
		t.Fatal(err)
	}
	if got := b.Failure(); got != error(re) {
		t.Errorf("once read: %v, want %v", got, re)
	}
}
