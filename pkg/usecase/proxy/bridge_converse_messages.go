package proxy

import (
	"encoding/json"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messageschat"
)

// messagesConverse serves the Messages API on a Bedrock deployment LiteLLM reaches through Converse:
// its Messages to Chat Completions adapter, then its Converse transformation.
var messagesConverse = &bridge{
	path:          llm.BedrockConversePath,
	upstreamError: converseUpstreamError,
	reportedTotal: converse.ReportedTotal,
	request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, error) {
		messages, optional, err := converseMessagesCall(body, upstream, opts)
		if err != nil {
			return nil, err
		}
		return converse.Request(converseModel(upstream), messages, optional, opts)
	},
	response: func(resp, req map[string]any, model, upstream string) (map[string]any, error) {
		messages, optional, err := converseMessagesCall(req, upstream, answeredRequest)
		if err != nil {
			return nil, err
		}
		chat, err := converse.Response(converseModel(upstream), resp, messages, optional)
		if err != nil {
			return nil, err
		}
		return messageschat.ResponseFromChat(chat, req, model)
	},
	chat: func(body map[string]any, upstream string) []any {
		messages, _, _ := converseMessagesCall(body, upstream, answeredRequest)
		return messages
	},
	stream: func(req map[string]any, model, upstream string) translate.Stream {
		_, optional, err := converseMessagesCall(req, upstream, answeredRequest)
		if err != nil {
			optional = map[string]any{}
		}
		return &converseMessagesStream{
			chunks: converse.NewStream(converseModel(upstream), optional),
			out:    messageschat.NewStreamWrapper(req, model),
		}
	},
}

// converseMessagesCall is the Chat Completions call LiteLLM makes for a Messages request and the
// Converse optional params of its parameters.
func converseMessagesCall(body map[string]any, upstream string, opts translate.RequestOptions) ([]any, map[string]any, error) {
	messages, chat, err := messageschat.RequestToChat(body, "bedrock/"+upstream, opts)
	if err != nil {
		return nil, nil, err
	}
	if chat["max_tokens"] == nil {
		// the request's is null, which LiteLLM's completion leaves out
		delete(chat, "max_tokens")
	}
	optional, err := converseOptional(converseModel(upstream), chat, opts)
	if err != nil {
		return nil, nil, err
	}
	return messages, optional, nil
}

// converseMessagesStream translates ConverseStream's events (named by their type; an exception as
// "exception") into the Messages API's; a failure ends the stream with an error event.
type converseMessagesStream struct {
	chunks *converse.Stream
	out    *messageschat.StreamWrapper
	failed bool
	roles
	failures
}

func (s *converseMessagesStream) Event(name string, data []byte, emit translate.Emit) error {
	if s.failed {
		return nil
	}
	payload, err := converseEvent(name, data)
	if err == nil {
		payload, err = s.chunks.Chunk(payload)
	}
	if err != nil {
		s.fail(emit, err)
		return nil
	}
	chunk := payload
	if !s.relays(chunk) {
		return nil
	}
	return s.out.Chunk(chunk, emit)
}

func (s *converseMessagesStream) fail(emit translate.Emit, err error) {
	status, message := s.record(err)
	s.failed = true
	data, _ := json.Marshal(messagesbridge.AnthropicError(status, message))
	emit("error", data)
}

func (s *converseMessagesStream) Close(emit translate.Emit) error {
	if s.failed {
		return nil
	}
	return s.out.Close(emit)
}
