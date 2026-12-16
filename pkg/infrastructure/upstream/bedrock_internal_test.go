package upstream

import (
	"fmt"
	"net/http"
	"testing"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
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
}
