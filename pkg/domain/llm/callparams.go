package llm

import (
	"maps"
	"slices"
)

// credentialParams are the parameters that make a call one on the caller's own deployment
// (is_clientside_credential), whatever their value.
var credentialParams = []string{"api_key", "api_base", "base_url"}

// callParams are the parameters of a call that say where it goes, with which credentials and headers
// and for how long: none of them is a field of the request the provider gets.
var callParams = append(slices.Clone(credentialParams),
	"api_version", "organization", "extra_headers", "headers", "timeout", "request_timeout", "stream_timeout",
	"aws_region_name", "aws_access_key_id", "aws_secret_access_key", "aws_session_token", "aws_profile_name",
	"aws_role_name", "aws_session_name", "aws_external_id", "aws_bedrock_runtime_endpoint",
	"azure_ad_token", "tenant_id", "client_id", "client_secret", "azure_scope")

// WithoutCallParams takes the callParams, and the credentials of any provider (IsCredentialField), out of
// body, a request about to be sent.
func WithoutCallParams(body map[string]any) {
	maps.DeleteFunc(body, func(k string, _ any) bool { return slices.Contains(callParams, k) || IsCredentialField(k) })
}
