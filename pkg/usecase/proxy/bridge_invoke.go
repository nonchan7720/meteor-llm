package proxy

import (
	"fmt"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messageschat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// invokeParams are the parameters AmazonInvokeConfig takes for a model of no provider it knows.
var invokeParams = []string{"max_tokens", "max_completion_tokens", "stream"}

// unknownInvoke fails a call LiteLLM makes a Chat Completions call of InvokeModel's for a model whose
// provider it cannot tell (llm.Deployment.UnknownInvokeProvider): for a parameter beyond
// invokeParams, which get_optional_params checks first, else with the 404 of AmazonInvokeConfig's
// transform_request.
func unknownInvoke(ct hook.CallType) *bridge {
	return &bridge{request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, error) {
		var chat map[string]any
		var err error
		switch ct {
		case hook.CallTypeAnthropicMessages:
			_, chat, err = messageschat.RequestToChat(body, "bedrock/"+upstream, opts)
		case hook.CallTypeResponses:
			_, chat, err = responsesbridge.ToChatRequest(body, "bedrock", upstream)
		default:
			_, chat = chatSplit(body)
		}
		if err == nil {
			err = responsesbridge.CheckSupportedParams("bedrock", upstream, chat, invokeParams, opts)
		}
		if err != nil {
			return nil, err
		}
		// a BedrockError, so it cools the deployment down as Bedrock's own 404 does
		return nil, &hook.ServiceError{Service: string(llm.ProviderBedrock), StatusCode: http.StatusNotFound,
			Class: "NotFoundError", Type: exceptionType(http.StatusNotFound),
			Message: fmt.Sprintf("InvokeModel's format for %s cannot be told, as it names no provider: use bedrock/converse/<model>", upstream)}
	}}
}
