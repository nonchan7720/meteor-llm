package bedrock

import (
	"slices"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// grounding is what of req Bedrock grades its answer against (_collect_grounding_blocks): the content parts that
// the client tagged `query`, or `grounding_source` in a system or developer message. The user and tools cannot
// tell what is true. Without such parts, contextual_grounding_from_messages takes the system and developer
// messages as the source, and the user's last message as the query. It is nil when the answer is not graded. The
// messages of a Responses request are read in its log alone, as in LiteLLM.
func (g *Guardrail) grounding(req *hook.Request, event guardrail.EventHook) []types.GuardrailContentBlock {
	messages, ok := jsonvalue.Array(req.Body["messages"])
	if !ok && event == guardrail.LoggingOnly {
		messages, _ = jsonvalue.Array(req.Body["input"])
	}
	var tagged, sources, queries []types.GuardrailContentBlock
	for _, m := range messages {
		msg, _ := jsonvalue.Object(m)
		trusted := slices.Contains([]any{"system", "developer"}, msg["role"])
		if msg["role"] == "user" {
			queries = nil
		}
		for _, part := range messageTexts(msg["content"]) {
			source := textBlock(part.text, types.GuardrailContentQualifierGroundingSource)
			query := textBlock(part.text, types.GuardrailContentQualifierQuery)
			switch {
			case part.tag == "query":
				tagged = append(tagged, query)
			case part.tag == "grounding_source" && trusted:
				tagged = append(tagged, source)
			}
			switch {
			case part.text == "":
			case trusted:
				sources = append(sources, source)
			case msg["role"] == "user":
				queries = append(queries, query)
			}
		}
	}
	if len(tagged) > 0 || !g.params.ContextualGroundingFromMessages || len(sources) == 0 || len(queries) == 0 {
		return tagged
	}
	return append(sources, queries...)
}

type messageText struct{ tag, text string }

// messageTexts are the texts of the content of a message, with the types of their parts (get_content_items_for_message).
func messageTexts(content any) []messageText {
	if text, ok := content.(string); ok {
		return []messageText{{text: text}}
	}
	var out []messageText
	parts, _ := jsonvalue.Array(content)
	for _, p := range parts {
		if text, ok := p.(string); ok {
			out = append(out, messageText{text: text})
			continue
		}
		part, _ := jsonvalue.Object(p)
		if text, ok := part["text"].(string); ok {
			tag, _ := part["type"].(string)
			out = append(out, messageText{tag, text})
		}
	}
	return out
}
