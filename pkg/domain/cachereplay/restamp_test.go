package cachereplay_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
)

func TestRestampResponsesEvent(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ in, want string }{
		// the event names the model last; the response it carries names it in place
		{`{"type":"response.created","response":{"id":"r","model":"gpt-4o","status":"in_progress"},"sequence_number":0}`,
			`{"type":"response.created","response":{"id":"r","model":"group","status":"in_progress"},"sequence_number":0,"model":"group"}`},
		{`{"type":"response.output_text.delta","delta":"hi","sequence_number":4}`,
			`{"type":"response.output_text.delta","delta":"hi","sequence_number":4,"model":"group"}`},
		// a response that names no model is left without one
		{`{"type":"response.created","response":{"id":"r","model":null}}`,
			`{"type":"response.created","response":{"id":"r","model":null},"model":"group"}`},
		{`{"type":"response.created","response":{"id":"r"},"model":null}`, `{"type":"response.created","response":{"id":"r"},"model":"group"}`},
		// named already, or no JSON object: as it is
		{`{"type":"x", "model": "group"}`, `{"type":"x", "model": "group"}`},
		{`: keepalive`, `: keepalive`},
	} {
		if got := string(cachereplay.RestampResponsesEvent([]byte(tt.in), "group")); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.in, got, tt.want)
		}
	}
}

func TestMessagesRestamper(t *testing.T) {
	t.Parallel()
	ping := "event: ping\ndata: {\"type\": \"ping\"}\n\n"
	start := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-x\"}}\n\n"
	restamped := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude\"}}\n\n"
	stop := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	r := cachereplay.NewMessagesRestamper("claude")
	for _, f := range [][2]string{{ping, ping}, {start, restamped}, {stop, stop}, {start, start}} {
		if got := r.Frame(f[0]); got != f[1] {
			t.Errorf("got %q, want %q", got, f[1])
		}
	}
	// an event before message_start ends the restamp
	r = cachereplay.NewMessagesRestamper("claude")
	if got := r.Frame(stop) + r.Frame(start); got != stop+start {
		t.Errorf("after another event: %q", got)
	}
	// "" restamps nothing
	if got := cachereplay.NewMessagesRestamper("").Frame(start); got != start {
		t.Errorf("no model: %q", got)
	}
}
