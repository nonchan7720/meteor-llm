package llm

import (
	"encoding/json"
	"os"
	"testing"
)

// TestBedrockRouteMatchesLiteLLM compares the routing with LiteLLM's own, recorded by
// testdata/gen/bedrock.py in LiteLLM's image.
func TestBedrockRouteMatchesLiteLLM(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/bedrock_routes.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Model           string  `json:"model"`
		Route           string  `json:"route"`
		MessagesConfig  *string `json:"messages_config"`
		OpenAIResponses bool    `json:"openai_responses"`
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if got := bedrockRouteOf(r.Model); got != r.Route {
			t.Errorf("%s: route %q, LiteLLM %q", r.Model, got, r.Route)
		}
		invoke := r.MessagesConfig != nil && *r.MessagesConfig == "AmazonAnthropicClaudeMessagesConfig"
		other := r.MessagesConfig != nil && !invoke
		if got := bedrockMessagesInvoke(r.Model); got != invoke {
			t.Errorf("%s: Messages through InvokeModel %v, LiteLLM %v", r.Model, got, ptr(r.MessagesConfig))
		}
		if got := bedrockMessagesOtherAPI(r.Model); got != other {
			t.Errorf("%s: Messages to another API %v, LiteLLM %v", r.Model, got, ptr(r.MessagesConfig))
		}
		if got := bedrockOpenAIResponses(r.Model); got != r.OpenAIResponses {
			t.Errorf("%s: OpenAI Responses surface %v, LiteLLM %v", r.Model, got, r.OpenAIResponses)
		}
	}
}

func ptr(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}
