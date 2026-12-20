package cachereplay

import (
	"errors"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// MessagesEventsKey is the key of the server-sent events LiteLLM stores for a streamed Messages
// API response (CACHED_STREAM_EVENTS_KEY): the events it sent the client, one per item, each with
// the blank line that ends it.
const MessagesEventsKey = "litellm_cached_anthropic_sse_events"

// Messages is the stream LiteLLM's proxy sends for a stream=true Messages API request that hits
// the cache: stored is the entry the cache holds ({"litellm_cached_anthropic_sse_events": [...]},
// as JSON), and the events are the stored events as they were sent (CachedAnthropicMessagesStreamIterator),
// with the model of message_start replaced by model, the model the client asked for, when it is
// set (AnthropicStreamModelRestamper). Only message_start names a model; an event before it other
// than a ping stops the replacement, as it does in LiteLLM.
func Messages(stored []byte, model string) ([]sse.Event, error) {
	entry, err := decodeObject(stored)
	if err != nil {
		return nil, err
	}
	frames, ok := asArray(entry.value(MessagesEventsKey))
	if !ok {
		return nil, errors.New("the stored entry has no " + MessagesEventsKey)
	}
	armed := model != ""
	out := make([]sse.Event, 0, len(frames))
	for _, f := range frames {
		frame, ok := f.(string)
		if !ok {
			// get_cached_stream_events keeps only the events that are text
			continue
		}
		if armed {
			switch {
			case strings.Contains(frame, "message_start"):
				frame = restampFrame(frame, model)
				armed = false
			case strings.Contains(frame, "data:") && !isPingFrame(frame):
				armed = false
			}
		}
		ev, _ := sse.NewReader(strings.NewReader(frame)).Next()
		ev.Raw = []byte(frame)
		out = append(out, ev)
	}
	return out, nil
}

// pingMarkers are what marks a ping (_PING_MARKERS).
var pingMarkers = []string{"event: ping", `"type": "ping"`, `"type":"ping"`}

func isPingFrame(frame string) bool {
	for _, m := range pingMarkers {
		if strings.Contains(frame, m) {
			return true
		}
	}
	return false
}

// restampFrame is frame with the model of its message_start data replaced (_restamped_frame): the
// data line is written again by json.dumps, the others are kept.
func restampFrame(frame, model string) string {
	var b strings.Builder
	for _, line := range splitLinesKeepEnds(frame) {
		b.WriteString(restampLine(line, model))
	}
	return b.String()
}

// restampLine is a data line of message_start with its message's model replaced
// (_restamped_data_line), line itself for any other.
func restampLine(line, model string) string {
	stripped := strings.TrimSpace(line)
	payload, ok := strings.CutPrefix(stripped, "data:")
	if !ok {
		return line
	}
	payload = strings.TrimSpace(payload)
	if payload == "" || payload == "[DONE]" {
		return line
	}
	event, err := decodeObject([]byte(payload))
	if err != nil || event.value("type") != "message_start" {
		return line
	}
	message, ok := asObject(event.value("message"))
	if !ok || message.value("model") == model {
		return line
	}
	event = event.with("message", message.with("model", model))
	terminator := line[len(strings.TrimRight(line, "\r\n")):]
	return "data: " + string(pythonJSON.encode(event)) + terminator
}

// splitLinesKeepEnds is s split into its lines, each with its line break (\r\n, \r or \n), as
// split_sse_lines_keepends splits them.
func splitLinesKeepEnds(s string) []string {
	var out []string
	for s != "" {
		i := strings.IndexAny(s, "\r\n")
		if i < 0 {
			out = append(out, s)
			break
		}
		end := i + 1
		if s[i] == '\r' && end < len(s) && s[end] == '\n' {
			end++
		}
		out = append(out, s[:end])
		s = s[end:]
	}
	return out
}
