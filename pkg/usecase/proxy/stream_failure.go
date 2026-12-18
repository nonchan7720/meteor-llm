package proxy

import (
	"encoding/json"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// nativeStream follows a provider's stream relayed as it is, for the event ending it on a failure.
type nativeStream struct {
	ct    hook.CallType
	model string
	// of a Responses stream: the response's id and creation time, the last sequence number
	id        string
	createdAt any
	sequence  any
}

func (n *nativeStream) see(data string) {
	if n.ct != hook.CallTypeResponses {
		return
	}
	var ev struct {
		Sequence json.RawMessage `json:"sequence_number"`
		Response *struct {
			ID        string          `json:"id"`
			CreatedAt json.RawMessage `json:"created_at"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(data), &ev) != nil {
		return
	}
	if ev.Sequence != nil {
		n.sequence = ev.Sequence
	}
	if ev.Response != nil && n.id == "" {
		n.id, n.createdAt = ev.Response.ID, ev.Response.CreatedAt
	}
}

// failure is the event ending the client's stream with the exception of status and message: the
// Messages API's error event, the Responses API's response.failed (as LiteLLM's proxy formats an
// exception raised while it relays a Responses stream).
func (n *nativeStream) failure(status int, message string) sse.Event {
	name := "error"
	var event any = messagesbridge.AnthropicError(status, message)
	if n.ct == hook.CallTypeResponses {
		name = "response.failed"
		event = map[string]any{
			"type":            name,
			"sequence_number": nextSequence(n.sequence),
			"response": map[string]any{
				"id": n.id, "object": "response", "created_at": n.createdAt, "status": "failed", "output": []any{},
				"error": map[string]any{"code": responsesbridge.FailureCode(status), "message": message},
				"model": n.model,
			},
		}
	}
	data, _ := translate.Marshal(event)
	return sse.Event{Name: name, Data: string(data), Raw: sse.Encode(name, data)}
}

// nextSequence is the sequence number after last, 0 when none came.
func nextSequence(last any) any {
	raw, _ := last.(json.RawMessage)
	var n int64
	if json.Unmarshal(raw, &n) != nil {
		return 0
	}
	return n + 1
}
