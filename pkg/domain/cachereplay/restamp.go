package cachereplay

import "strings"

// RestampResponsesEvent is the data of a Responses API stream event as LiteLLM's proxy hands it to
// the client with model as the model the stream names (_restamp_streaming_chunk_model,
// litellm/proxy/proxy_server.py): the response the event carries names model unless it names none
// (_restamp_nested_response_model), and so does the event itself, last of its fields (the proxy's
// model_copy(update={"model": ...}) of every event). Data that is no JSON object is kept.
func RestampResponsesEvent(data []byte, model string) []byte {
	ev, err := decodeObject(data)
	if err != nil {
		return data
	}
	changed := false
	if resp, ok := asObject(ev.value("response")); ok {
		if m := resp.value("model"); m != nil && m != any(model) {
			ev, changed = ev.with("response", resp.with("model", model)), true
		}
	}
	if ev.value("model") != any(model) {
		ev, changed = ev.with("model", model), true
	}
	if !changed {
		return data
	}
	return pydantic.encode(ev)
}

// MessagesRestamper restamps the model of a Messages API stream, frame by frame, as LiteLLM's
// proxy does to every Messages stream it sends (AnthropicStreamModelRestamper,
// litellm/proxy/anthropic_endpoints/streaming_model_restamp.py): the message of the stream's
// message_start names the model the client asked for. Only message_start names a model; a frame
// before it other than a ping stops the restamp. Its zero value restamps nothing.
type MessagesRestamper struct {
	model string
	armed bool
}

// NewMessagesRestamper restamps a stream with model; "" restamps nothing.
func NewMessagesRestamper(model string) *MessagesRestamper {
	return &MessagesRestamper{model: model, armed: model != ""}
}

// Frame is frame, the stream's next SSE frame, as the client gets it.
func (r *MessagesRestamper) Frame(frame string) string {
	if r == nil || !r.armed {
		return frame
	}
	switch {
	case strings.Contains(frame, "message_start"):
		r.armed = false
		return restampFrame(frame, r.model)
	case strings.Contains(frame, "data:") && !isPingFrame(frame):
		r.armed = false
	}
	return frame
}
