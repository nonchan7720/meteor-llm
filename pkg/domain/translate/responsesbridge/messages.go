package responsesbridge

// ChatMessages are a Responses request's instructions and input as Chat Completions messages, as
// LiteLLM's Responses guardrail translation resolves them for the complexity router
// (get_structured_messages). nil when the input cannot be converted.
func ChatMessages(body map[string]any) []map[string]any {
	plan, err := planTools(body["tools"])
	if err != nil {
		plan = &toolPlan{}
	}
	messages, err := convertInput(body, plan, true)
	if err != nil {
		return nil
	}
	return messages
}
