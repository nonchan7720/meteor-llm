package azurechat

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// encryptedContentHelp is the help LiteLLM adds to Azure's refusal of encrypted content another
// deployment made (_map_azure_exception).
const encryptedContentHelp = "\n\n" +
	"This error occurs when load balancing Responses API across deployments with different API keys.\n" +
	"   Encrypted content is tied to the organization that created it and cannot be decrypted by other organizations.\n\n" +
	"   Solution: Enable 'encrypted_content_affinity' to route follow-up requests to the correct deployment:\n\n" +
	"   router_settings:\n" +
	"     enable_pre_call_checks: true\n" +
	"     optional_pre_call_checks:\n" +
	"       - encrypted_content_affinity\n\n" +
	"   Learn more: https://docs.litellm.ai/docs/response_api#encrypted-content-affinity-multi-region-load-balancing"

// MapError is the status, LiteLLM exception class and message of Azure's Chat Completions error
// response with status and body, as LiteLLM's _map_azure_exception
// (litellm/litellm_core_utils/exception_mapping_utils.py) raises it: the message is the
// exception's, "litellm.<class>: AzureException <kind> - <Azure's message>".
func MapError(status int, body string) (int, string, string) {
	class := llm.ProviderErrorClass(llm.ProviderAzure, status, body)
	message := errorMessage(body)
	var detail string
	switch {
	case class == "InternalServerError" && strings.Contains(body, "Internal server error"):
		detail = "AzureException Internal server error - " + message
	case class == "ContentPolicyViolationError":
		// AzureOpenAIExceptionMapping.create_content_policy_violation_error: Azure's own message, and
		// ContentPolicyViolationError is a BadRequestError
		return status, class, "litellm.BadRequestError: litellm.ContentPolicyViolationError: " + message
	case class == "ContextWindowExceededError":
		// a ContextWindowExceededError is a BadRequestError
		return status, class, "litellm.ContextWindowExceededError: litellm.BadRequestError: AzureException ContextWindowExceededError - " + message
	case class == "BadRequestError" && (strings.Contains(body, "invalid_encrypted_content") || strings.Contains(body, "could not be verified")):
		detail = "AzureException - " + message + encryptedContentHelp
	case class == "NotFoundError" && strings.Contains(body, "DeploymentNotFound"):
		detail = "AzureException NotFoundError - " + message
	case status == http.StatusBadRequest && strings.Contains(body, "invalid_request_error"):
		detail = "AzureException BadRequestError - " + message
	case status == http.StatusBadRequest:
		detail = "AzureException - " + message
	case status == http.StatusUnprocessableEntity:
		detail = "AzureException BadRequestError - " + message
	default:
		detail = "AzureException " + class + " - " + message
	}
	return status, class, "litellm." + class + ": " + detail
}

// MapStreamError is the status, class and message of the exception LiteLLM's proxy answers the client with
// for an error in Azure's stream, which has no status of its own: _map_azure_exception goes by its code and
// message alone.
func MapStreamError(code, message string) (int, string, string) {
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": message}})
	status, class, mapped := MapError(http.StatusBadRequest, string(body))
	switch class {
	case "InternalServerError":
		status = http.StatusInternalServerError
	case "NotFoundError":
		status = http.StatusNotFound
	case "BadRequestError":
		if code != "invalid_encrypted_content" && !strings.Contains(message, "could not be verified") &&
			!strings.Contains(message, "invalid_request_error") {
			return http.StatusInternalServerError, "APIError", message
		}
	}
	return status, class, mapped
}

// errorMessage is the message of Azure's error body ({"error": {"message"}}), else the body: the
// message of the openai SDK's APIStatusError LiteLLM's AzureOpenAIError carries.
func errorMessage(body string) string {
	var e struct {
		Error struct {
			Message any `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &e) == nil {
		if m, ok := e.Error.Message.(string); ok && m != "" {
			return m
		}
	}
	return body
}
