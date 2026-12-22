package hook

import (
	"slices"
	"strings"
)

// proxyOwnedMetadataFields are the metadata keys LiteLLM's proxy owns
// (_UNTRUSTED_METADATA_CONTROL_FIELDS in proxy/litellm_pre_call_utils.py, v1.113.0): pipeline state
// that only the proxy writes, so a client's value is never trusted.
var proxyOwnedMetadataFields = []string{
	"used_client_oauth_token", "claude_subscription_usage", "disable_global_guardrails",
	"disable_global_guardrail", "opted_out_global_guardrails", "pillar_response_headers",
	"_pillar_response_headers_trusted", "pillar_flagged", "pillar_scanners", "pillar_evidence",
	"pillar_evidence_truncated", "pillar_session_id_response", "applied_guardrails", "applied_policies",
	"policy_sources", "guardrail_scan_ids", "guardrail_scan_metadata", "routing_decision",
	"litellm_gateway_injected_cache", "_session_deployment_affinity_ttl",
	"_session_deployment_affinity_conversation", "_consumed_request_tags", "_routing_request_tags",
	"internal_call_origin", "litellm_session_id_inherited", "billed_retry_attempt",
	"_managed_background_response", "standard_logging_object", "litellm_roi_estimator",
	"proxy_server_request", "secret_fields", "_guardrail_pipelines", "_pipeline_managed_guardrails",
	"client_disconnected", "error_information", "_failover_excluded_ids",
	"_pre_call_executed_guardrails", "_agentic_loop_depth", "max_agentic_loops",
}

// ProxyOwnedMetadataKey reports whether a metadata key belongs to the proxy, not the client, as
// LiteLLM's _is_proxy_owned_metadata_key does: a user_api_key_ field, or one of the proxy's
// pipeline fields.
func ProxyOwnedMetadataKey(k string) bool {
	return strings.HasPrefix(k, "user_api_key_") || slices.Contains(proxyOwnedMetadataFields, k)
}

// StripProxyOwnedMetadata takes the proxy-owned keys out of a client's metadata buckets (its
// metadata and litellm_metadata), in place, as LiteLLM's add_litellm_data_to_request does before
// anything reads them: neither the log's requester metadata nor the provider sees them. A nil
// bucket is skipped.
func StripProxyOwnedMetadata(buckets ...map[string]any) {
	for _, m := range buckets {
		for k := range m {
			if ProxyOwnedMetadataKey(k) {
				delete(m, k)
			}
		}
	}
}
