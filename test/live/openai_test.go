//go:build live && unix

package live

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

var weatherTool = map[string]any{
	"type": "function", "name": "get_weather", "description": "Get the weather of a city",
	"parameters": map[string]any{
		"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"},
	},
}

// responsesReply is the part of a Responses API response the tests read.
type responsesReply struct {
	ID         string
	Object     string
	Status     string
	OutputText string `json:"output_text"`
	Output     []struct {
		Type      string
		Name      string
		CallID    string `json:"call_id"`
		Arguments string
		Content   []struct{ Type, Text string }
	}
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	}
}

func (r responsesReply) text() string {
	var b strings.Builder
	for _, o := range r.Output {
		for _, c := range o.Content {
			if c.Type == "output_text" {
				b.WriteString(c.Text)
			}
		}
	}
	return b.String()
}

func TestResponses(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		mark := logs.mark()
		var got responsesReply
		r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{"model": modelName, "input": "Reply with exactly: meteor-live-ok"})
		if err == nil {
			err = r.decode(&got)
		}
		switch {
		case err != nil:
			return err
		case got.Object != "response" || got.Status != "completed" || !strings.HasPrefix(got.ID, "resp_"):
			return fmt.Errorf("object %q, status %q, id %q", got.Object, got.Status, got.ID)
		case !strings.Contains(got.text(), "meteor-live-ok") || got.OutputText != got.text():
			return fmt.Errorf("text %q, output_text %q", got.text(), got.OutputText)
		case got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0:
			return fmt.Errorf("usage %+v", got.Usage)
		}
		return checkLogged(mark, "aresponses")
	})
}

func TestResponsesStream(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		mark := logs.mark()
		r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{"model": modelName, "input": "Reply with exactly: meteor-stream-ok", "stream": true})
		if err != nil {
			return err
		}
		evs, err := events(r)
		if err != nil {
			return err
		}
		if len(evs) < 3 || evs[0].data["type"] != "response.created" || evs[len(evs)-1].data["type"] != "response.completed" {
			return fmt.Errorf("events %v", types(evs))
		}
		var deltas strings.Builder
		var done string
		for _, e := range evs {
			if e.name != "" && e.name != e.data["type"] {
				return fmt.Errorf("event %q has type %v", e.name, e.data["type"])
			}
			switch e.data["type"] {
			case "response.output_text.delta":
				fmt.Fprint(&deltas, e.data["delta"])
			case "response.output_text.done":
				done = fmt.Sprint(e.data["text"])
			}
		}
		var completed responsesReply
		b, _ := json.Marshal(evs[len(evs)-1].data["response"])
		if err := json.Unmarshal(b, &completed); err != nil {
			return err
		}
		if deltas.String() == "" || deltas.String() != done || completed.text() != done || !strings.Contains(done, "meteor-stream-ok") {
			return fmt.Errorf("deltas %q, done %q, completed %q", deltas.String(), done, completed.text())
		}
		return checkLogged(mark, "aresponses")
	})
}

// TestResponsesToolRoundTrip calls a tool, then gives the model its result.
func TestResponsesToolRoundTrip(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		input := []any{map[string]any{"role": "user", "content": "What is the weather in Tokyo? Use the tool, then tell me."}}
		var got responsesReply
		r, err := post(meteorURL, virtualKey, "/v1/responses", map[string]any{
			"model": modelName, "input": input, "tools": []any{weatherTool}, "tool_choice": "required",
		})
		if err == nil {
			err = r.decode(&got)
		}
		if err != nil {
			return err
		}
		var call map[string]any
		for _, o := range got.Output {
			if o.Type == "function_call" {
				var args struct{ City string }
				if o.Name != "get_weather" || o.CallID == "" || json.Unmarshal([]byte(o.Arguments), &args) != nil || !strings.Contains(strings.ToLower(args.City), "tokyo") {
					return fmt.Errorf("function call %s(%s) %q", o.Name, o.Arguments, o.CallID)
				}
				call = map[string]any{"type": "function_call", "call_id": o.CallID, "name": o.Name, "arguments": o.Arguments}
			}
		}
		if call == nil {
			return fmt.Errorf("no function call: %+v", got.Output)
		}
		input = append(input, call, map[string]any{"type": "function_call_output", "call_id": call["call_id"], "output": `{"weather":"sunny","celsius":31}`})
		got = responsesReply{}
		r, err = post(meteorURL, virtualKey, "/v1/responses", map[string]any{"model": modelName, "input": input, "tools": []any{weatherTool}})
		if err == nil {
			err = r.decode(&got)
		}
		if err != nil {
			return err
		}
		if text := strings.ToLower(got.text()); !strings.Contains(text, "sunny") && !strings.Contains(text, "31") {
			return fmt.Errorf("the answer does not use the tool's result: %q", got.text())
		}
		return nil
	})
}

// messagesReply is the part of a Messages API response the tests read.
type messagesReply struct {
	Type       string
	Role       string
	Model      string
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type, Text, Name, ID string
		Input                map[string]any
	}
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	}
}

// TestMessages sends the Messages API to the OpenAI-compatible deployment: meteor-llm bridges it.
func TestMessages(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		mark := logs.mark()
		var got messagesReply
		r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
			"model": modelName, "max_tokens": 200, "messages": []any{map[string]any{"role": "user", "content": "Reply with exactly: meteor-bridge-ok"}},
		})
		if err == nil {
			err = r.decode(&got)
		}
		switch {
		case err != nil:
			return err
		case got.Type != "message" || got.Role != "assistant" || got.Model != modelName || got.StopReason != "end_turn":
			return fmt.Errorf("type %q, role %q, model %q, stop_reason %q", got.Type, got.Role, got.Model, got.StopReason)
		case len(got.Content) == 0 || got.Content[0].Type != "text" || !strings.Contains(got.Content[0].Text, "meteor-bridge-ok"):
			return fmt.Errorf("content %+v", got.Content)
		case got.Usage.InputTokens <= 0 || got.Usage.OutputTokens <= 0:
			return fmt.Errorf("usage %+v", got.Usage)
		}
		return checkLogged(mark, "anthropic_messages")
	})
}

func TestMessagesStream(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
			"model": modelName, "max_tokens": 200, "stream": true,
			"messages": []any{map[string]any{"role": "user", "content": "Reply with exactly: meteor-stream-ok"}},
		})
		if err != nil {
			return err
		}
		evs, err := events(r)
		if err != nil {
			return err
		}
		if len(evs) < 4 || evs[0].name != "message_start" || evs[len(evs)-1].name != "message_stop" {
			return fmt.Errorf("events %v", types(evs))
		}
		var text strings.Builder
		var stop any
		for _, e := range evs {
			if e.name != e.data["type"] {
				return fmt.Errorf("event %q has type %v", e.name, e.data["type"])
			}
			switch e.name {
			case "content_block_delta":
				d, _ := e.data["delta"].(map[string]any)
				fmt.Fprint(&text, d["text"])
			case "message_delta":
				d, _ := e.data["delta"].(map[string]any)
				stop = d["stop_reason"]
			}
		}
		if !strings.Contains(text.String(), "meteor-stream-ok") || stop != "end_turn" {
			return fmt.Errorf("text %q, stop_reason %v", text.String(), stop)
		}
		return nil
	})
}

func TestMessagesTool(t *testing.T) {
	needPool(t)
	attempt(t, func() error {
		var got messagesReply
		r, err := post(meteorURL, virtualKey, "/v1/messages", map[string]any{
			"model": modelName, "max_tokens": 300, "tool_choice": map[string]any{"type": "any"},
			"tools":    []any{map[string]any{"name": "get_weather", "description": "Get the weather of a city", "input_schema": weatherTool["parameters"]}},
			"messages": []any{map[string]any{"role": "user", "content": "What is the weather in Tokyo?"}},
		})
		if err == nil {
			err = r.decode(&got)
		}
		if err != nil {
			return err
		}
		for _, c := range got.Content {
			if c.Type == "tool_use" && c.Name == "get_weather" && c.ID != "" && strings.Contains(strings.ToLower(fmt.Sprint(c.Input["city"])), "tokyo") && got.StopReason == "tool_use" {
				return nil
			}
		}
		return fmt.Errorf("stop_reason %q, content %+v", got.StopReason, got.Content)
	})
}

// TestBlockedKey is answered by meteor-llm alone.
func TestBlockedKey(t *testing.T) {
	var key struct{ Key string }
	r, err := post(meteorURL, masterKey, "/key/generate", map[string]any{"key_alias": "live-blocked"})
	if err == nil {
		err = r.decode(&key)
	}
	if err != nil {
		t.Fatal(err)
	}
	if r, err := post(meteorURL, masterKey, "/key/block", map[string]any{"key": key.Key}); err != nil || r.status != http.StatusOK {
		t.Fatalf("/key/block: %v %s", err, r.body)
	}
	r, err = post(meteorURL, key.Key, "/v1/responses", map[string]any{"model": modelName, "input": "hi"})
	if err != nil || r.status != http.StatusUnauthorized || !strings.Contains(string(r.body), "Key is blocked") {
		t.Fatalf("a blocked key: %v HTTP %d %s", err, r.status, r.body)
	}
}

func types(evs []event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = eventType(e)
	}
	return out
}

func eventType(e event) string {
	if e.name != "" {
		return e.name
	}
	return fmt.Sprint(e.data["type"])
}
