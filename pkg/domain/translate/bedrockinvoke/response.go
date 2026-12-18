package bedrockinvoke

// InvokeResponse is the Messages API response of an InvokeModel response body, as LiteLLM relays it: as Bedrock
// sent it, with a null stop_sequence when Bedrock leaves it out.
func InvokeResponse(body map[string]any) map[string]any {
	if _, ok := body["stop_sequence"]; !ok {
		body["stop_sequence"] = nil
	}
	return body
}
