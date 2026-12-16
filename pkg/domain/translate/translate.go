// Package translate holds what the translations between the OpenAI Responses API and the Anthropic
// Messages API (its subpackages) share.
package translate

// Emit writes one server-sent event of the client's stream: its event name and its data.
type Emit func(event string, data []byte)

// Stream translates a provider's event stream into the client's API, event by event.
type Stream interface {
	// Event translates one event of the provider's stream (its name, possibly empty, and its data),
	// emitting the client's events it makes, none or several. An error ends the stream.
	Event(name string, data []byte, emit Emit) error
	// Close ends the stream once the provider's stream has ended, emitting what is left (the
	// closing events of a stream that stopped early, for one).
	Close(emit Emit) error
}
