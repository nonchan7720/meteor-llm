package router

import (
	"maps"
	"slices"
)

// stampKeys are the metadata keys LiteLLM's pre-routing stamps for the routing attempt, or clears
// when it stamps none (_record_routing_decision and _stamp_or_clear_metadata_key in
// router_rust/steps/prerouting.py). The router stamps none of them, so a client's never stays.
var stampKeys = []string{
	"_autorouter_baseline_route", "routing_decision", "_session_deployment_affinity_ttl",
	"_session_deployment_affinity_conversation", "_consumed_request_tags",
}

// ClearStamps takes the routing stamps out of the proxy's own metadata, in place, as LiteLLM's
// pre-routing does before a deployment is picked. A nil map is skipped.
func ClearStamps(m map[string]any) {
	for _, k := range stampKeys {
		delete(m, k)
	}
}

// WithoutStamps is a client metadata bucket as the provider gets it after pre-routing: without the
// routing stamps. LiteLLM clears them only after the proxy took the requester metadata it logs, so
// the request's own bucket keeps them (for the log) and this returns a copy when it has any.
func WithoutStamps(m map[string]any) map[string]any {
	if !slices.ContainsFunc(stampKeys, func(k string) bool { _, ok := m[k]; return ok }) {
		return m
	}
	m = maps.Clone(m)
	ClearStamps(m)
	return m
}
