package apiformat

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// sender is whose words a text of a request is, for a guardrail whose settings leave some out (see
// guardrail.Scope).
type sender int

const (
	fromOther sender = iota
	fromSystem
	// fromTool is what a tool put out or found, and fromToolMessage any other text of its message
	fromTool
	fromToolMessage
	// fromFunction is the result of a function, the form that tools had before
	fromFunction
)

// noMessage is the message of a text that is in none: a system prompt, the variables of a stored prompt.
const noMessage = -1

// sentBy is slots as the words of who, where they are not known to be another's.
func sentBy(who sender, slots []Slot) []Slot {
	for i := range slots {
		if slots[i].from == fromOther {
			slots[i].from = who
		}
	}
	return slots
}

// systemPrompt is slots as the texts of a request's system prompt.
func systemPrompt(slots []Slot) []Slot {
	for i := range slots {
		slots[i].from, slots[i].message = fromSystem, noMessage
	}
	return slots
}

// ofMessage is slots as the texts of the message msg, the i-th of its list, from the role it names.
func ofMessage(i int, msg map[string]any, slots []Slot) []Slot {
	for j := range slots {
		slots[j].message = i
	}
	role, _ := msg["role"].(string)
	switch strings.ToLower(role) {
	case "system":
		return sentBy(fromSystem, slots)
	case "tool":
		return sentBy(fromToolMessage, slots)
	case "function":
		return sentBy(fromFunction, slots)
	}
	return slots
}

// inScope are those of slots that a guardrail with the scope s checks on event. As in LiteLLM, during_call reads
// the messages of the OpenAI APIs whatever s leaves out.
func inScope(callType hook.CallType, slots []Slot, s guardrail.Scope, event guardrail.EventHook) []Slot {
	during, messages := event == guardrail.DuringCall, callType == hook.CallTypeAnthropicMessages
	if during && !messages {
		return slots
	}
	return slices.DeleteFunc(slots, func(slot Slot) bool {
		// a system message among those of the Messages API is not its trusted system prompt
		system := slot.from == fromSystem && (!messages || slot.message == noMessage)
		// there during_call knows the results of tools by their blocks alone
		tool := slot.from == fromTool || slot.from == fromToolMessage && !during
		switch {
		case s.SkipSystem && system, s.SkipTool && tool:
			return true
		case s.OnlyToolResults && during:
			return system
		}
		return s.OnlyToolResults && !tool && slot.from != fromFunction
	})
}

// latestUser are the positions of those of slots that are of the user's last message, as event reads them, with
// the variables of a stored prompt, which the user gives too. The results of tools are not the user's.
func latestUser(callType hook.CallType, body map[string]any, slots []Slot, event guardrail.EventHook) []int {
	last := lastUserMessages(callType, body, event)
	latest := []int{}
	for i, slot := range slots {
		if slot.from == fromOther && (slot.message == noMessage || slices.Contains(last, slot.message)) {
			latest = append(latest, i)
		}
	}
	return latest
}

// lastUserMessages are the indexes of the user's last message in its list, none without one. Before a message that
// LiteLLM reads nothing of there is another: the last of those it reads.
func lastUserMessages(callType hook.CallType, body map[string]any, event guardrail.EventHook) []int {
	var last []int
	for i, m := range slices.Backward(messagesOf(callType, body)) {
		msg, ok := asMap(m)
		if !ok {
			if _, text := m.(string); text {
				return append(last, i)
			}
			continue
		}
		typ, _ := msg["type"].(string)
		switch {
		case callType == hook.CallTypeResponses && msg["role"] == nil && msg["content"] != nil && !outputs[typ]:
			// an item that names no role is the user's, whatever its type
			return append(last, i)
		case msg["role"] != "user" || callType == hook.CallTypeResponses && msg["content"] == nil:
		case callType != hook.CallTypeAnthropicMessages || event == guardrail.DuringCall || readAsUser(msg):
			return append(last, i)
		case !onlyToolResults(msg):
			// one of the results of tools becomes the messages of the tools
			last = append(last, i)
		}
	}
	return last
}

// readAsUser is whether LiteLLM makes a user's message of msg, of the Messages API.
func readAsUser(msg map[string]any) bool {
	if text, ok := msg["content"].(string); ok {
		return text != ""
	}
	return slices.ContainsFunc(asList(msg["content"]), func(b any) bool {
		block, _ := asMap(b)
		switch block["type"] {
		case "text":
			return true
		case "image", "document":
			return imageURL(block) != ""
		}
		return false
	})
}

// outputs are the input items that LiteLLM reads as the message of a tool.
var outputs = map[string]bool{"function_call_output": true, "custom_tool_call_output": true, "computer_call_output": true}

func onlyToolResults(msg map[string]any) bool {
	blocks := asList(msg["content"])
	return len(blocks) > 0 && !slices.ContainsFunc(blocks, func(b any) bool {
		block, _ := asMap(b)
		return block["type"] != "tool_result"
	})
}

// messagesOf is the list of messages of a request body.
func messagesOf(callType hook.CallType, body map[string]any) []any {
	if callType == hook.CallTypeResponses {
		return asList(body["input"])
	}
	return asList(body["messages"])
}

// attachmentsInScope are the attachments of a request that a guardrail with the scope s checks, on any event.
func attachmentsInScope(callType hook.CallType, body map[string]any, s guardrail.Scope) []guardrail.Attachment {
	kept := func(int) bool { return true }
	if s.LatestUser {
		// the last message that names the role user, though it hold only results of tools, and those whose texts are
		// read
		last := append(lastUserMessages(callType, body, guardrail.DuringCall), lastUserMessages(callType, body, guardrail.PreCall)...)
		for i, m := range slices.Backward(messagesOf(callType, body)) {
			if msg, _ := asMap(m); msg["role"] == "user" {
				last = append(last, i)
				break
			}
		}
		kept = func(i int) bool { return slices.Contains(last, i) }
	}
	return attachments(callType, body, kept, func(b attachmentBlock) bool {
		if b.tool {
			return !s.SkipTool
		}
		return !s.OnlyToolResults
	})
}
