// Package translate holds what the translations between the OpenAI Responses API and the Anthropic
// Messages API (its subpackages) share.
package translate

import (
	"bytes"
	"encoding/json"
)

// Emit writes one server-sent event of the client's stream: its event name and its data.
type Emit func(event string, data []byte)

// Unsent is the event name of an event the proxy reads (its logging, its cost) but does not send the
// client: the usage of a Chat Completions stream the client did not ask for, which LiteLLM still
// logs.
const Unsent = "\x00unsent"

// Stream translates a provider's event stream into the client's API, event by event.
type Stream interface {
	// Event translates one event of the provider's stream (its name, possibly empty, and its data),
	// emitting the client's events it makes, none or several. An error ends the stream.
	Event(name string, data []byte, emit Emit) error
	// Close ends the stream once the provider's stream has ended, emitting what is left (the
	// closing events of a stream that stopped early, for one).
	Close(emit Emit) error
}

// RequestOptions are how a request is translated.
type RequestOptions struct {
	// DropParams leaves out what the other API has no equivalent for, instead of failing the
	// request (LiteLLM's drop_params).
	DropParams bool
	// Client, if set, is the body the client sent, which gives the order of the keys of what is
	// written as text.
	Client []byte
	// Betas are the betas the request's anthropic-beta header names, as the provider takes them (Bedrock's
	// Converse API, which reads them from the body as well).
	Betas []string
	// Provider is the deployment's, as LiteLLM names it, for the errors that name it.
	Provider string
	// Levels, if set, are the reasoning effort levels the deployment declares.
	Levels EffortLevels
	// Efforts, if set, is what is known of the reasoning efforts of an OpenAI model that a Messages API call is
	// sent to.
	Efforts ModelEfforts
}

// ModelEfforts is what is known of a model's reasoning efforts (cost.ModelEfforts).
type ModelEfforts interface {
	// MapsBare is whether an output_config.effort counts without a thinking.
	MapsBare() bool
	// Off is the effort that turns reasoning off, "" for none; dropped is whether a call that drops parameters
	// leaves it out.
	Off(drop, betweenTools bool) (level string, dropped bool)
	// Lower is the effort, or the nearest one the model takes.
	Lower(effort string) string
	// Known is whether it is one of OpenAI's efforts, and Excludes whether the model is known not to take it.
	Known(effort string) bool
	Excludes(effort string) bool
}

// EffortLevels are the reasoning effort levels a deployment declares (effortlevels.Levels).
type EffortLevels interface {
	// Round is requested, an effort or an object with one, rounded to the levels, and whether an effort is
	// left of it.
	Round(requested any, drop bool) (value any, sends bool)
	// Settle rounds what the Chat Completions parameters chat say of reasoning to the levels, for model.
	Settle(chat map[string]any, model ChatModel, drop bool) error
}

// ChatModel is what a model takes of Chat Completions parameters.
type ChatModel struct {
	// Supported are the parameters it takes.
	Supported []string
	// AdaptThinking, if set, puts the enabled thinking of params in the adaptive form of a model that takes no
	// other, with the effort of its budget as their output_config.
	AdaptThinking func(params map[string]any, drop bool) error
}

// Failer is a Stream that ends the client's stream with an error when reading the provider's
// stream failed: the exception of the status and message LiteLLM's mapping gives the failure.
type Failer interface {
	Fail(emit Emit, status int, message string) error
}

// IncompleteStreamMessage is LiteLLM's INCOMPLETE_STREAM_ERROR_MESSAGE, the error a stream that ends without
// its terminal event ends with.
const IncompleteStreamMessage = "Provider stream ended before emitting a message_stop event; the response is " +
	"incomplete and any partial content (e.g. tool_use input JSON) may be truncated."

// Marshal is v as JSON without HTML escaping, as LiteLLM's json.dumps leaves <, > and & as they are.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
