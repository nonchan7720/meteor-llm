package router

// stampKeys are the metadata keys LiteLLM's pre-routing stamps for the routing attempt, or clears
// when it stamps none (_record_routing_decision and _stamp_or_clear_metadata_key in
// router_rust/steps/prerouting.py). The router stamps none of them, so a client's never stays.
var stampKeys = []string{
	"_autorouter_baseline_route", "routing_decision", "_session_deployment_affinity_ttl",
	"_session_deployment_affinity_conversation", "_consumed_request_tags",
}

// ClearStamps takes the routing stamps out of a request's metadata buckets (its metadata and
// litellm_metadata), in place, as LiteLLM's pre-routing does before a deployment is picked: neither
// the provider nor the log sees them. A nil bucket is skipped.
func ClearStamps(buckets ...map[string]any) {
	for _, m := range buckets {
		for _, k := range stampKeys {
			delete(m, k)
		}
	}
}
