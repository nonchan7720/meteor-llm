package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// responsesConverse serves the Responses API on a Bedrock deployment LiteLLM reaches through
// Converse: its Responses API bridge to Chat Completions, then its Converse transformation.
var responsesConverse = &bridge{
	path: llm.BedrockConversePath,
	request: func(body map[string]any, upstream string) (map[string]any, error) {
		messages, optional, err := converseCall(body, upstream)
		if err != nil {
			return nil, err
		}
		return converse.Request(converseModel(upstream), messages, optional)
	},
	response: func(resp, req map[string]any, model, upstream string) (map[string]any, error) {
		messages, optional, err := converseCall(req, upstream)
		if err != nil {
			return nil, err
		}
		chat, err := converse.Response(converseModel(upstream), resp, messages, optional)
		if err != nil {
			return nil, err
		}
		return responsesbridge.FromChatResponse(chat, req, model), nil
	},
	stream: func(req map[string]any, model, upstream string) translate.Stream {
		_, optional, err := converseCall(req, upstream)
		if err != nil {
			optional = map[string]any{}
		}
		return &converseResponsesStream{
			chunks: converse.NewStream(converseModel(upstream), optional),
			out:    responsesbridge.NewChatStream(req, model),
		}
	},
}

// converseModel is the model id LiteLLM's Converse transformation is given: the deployment's model
// without the converse/ route.
func converseModel(upstream string) string {
	return strings.TrimPrefix(upstream, "converse/")
}

// converseCall is the chat pivot of a Responses request and the Converse optional params of its
// parameters.
func converseCall(body map[string]any, upstream string) ([]any, map[string]any, error) {
	messages, chat, err := responsesbridge.ToChatRequest(body)
	if err != nil {
		return nil, nil, err
	}
	model := converseModel(upstream)
	if err := responsesbridge.CheckSupportedParams("bedrock", model, chat, converse.SupportedParams(model)); err != nil {
		return nil, nil, err
	}
	optional, err := converse.MapParams(model, chat)
	if err != nil {
		return nil, nil, err
	}
	return messages, optional, nil
}

// converseResponsesStream translates ConverseStream's events (named by their type; an exception as
// "exception") into the Responses API's.
type converseResponsesStream struct {
	chunks *converse.Stream
	out    *responsesbridge.ChatStream
}

func (s *converseResponsesStream) Event(name string, data []byte, emit translate.Emit) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil || payload == nil {
		s.out.Fail(emit, fmt.Sprintf("Bedrock stream event %q is not a JSON object", name))
		return nil
	}
	if name == "exception" {
		s.out.Fail(emit, fmt.Sprintf("BedrockException - %v: %v", payload["exceptionType"], payload["message"]))
		return nil
	}
	chunk, err := s.chunks.Chunk(payload)
	if err != nil {
		s.out.Fail(emit, err.Error())
		return nil
	}
	s.out.Chunk(chunk, emit)
	return nil
}

func (s *converseResponsesStream) Close(emit translate.Emit) error {
	return s.out.Close(emit)
}
