package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// responsesConverse serves the Responses API on a Bedrock deployment LiteLLM reaches through
// Converse: its Responses API bridge to Chat Completions, then its Converse transformation.
var responsesConverse = &bridge{
	path:          llm.BedrockConversePath,
	upstreamError: converseUpstreamError,
	request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, error) {
		messages, optional, err := converseCall(body, upstream, opts)
		if err != nil {
			return nil, err
		}
		return converse.Request(converseModel(upstream), messages, optional, opts)
	},
	response: func(resp, req map[string]any, model, upstream string) (map[string]any, error) {
		messages, optional, err := converseCall(req, upstream, answeredRequest)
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
		_, optional, err := converseCall(req, upstream, answeredRequest)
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
func converseCall(body map[string]any, upstream string, opts translate.RequestOptions) ([]any, map[string]any, error) {
	model := converseModel(upstream)
	messages, chat, err := responsesbridge.ToChatRequest(body, "bedrock", model)
	if err != nil {
		return nil, nil, err
	}
	optional, err := converseOptional(model, chat, opts)
	if err != nil {
		return nil, nil, err
	}
	return messages, optional, nil
}

// converseOptional is get_optional_params for a Chat Completions call on a Converse model: the
// parameters the model does not support are refused (or dropped), the others mapped, and the fields
// that are no OpenAI parameter passed on as they are.
func converseOptional(model string, chat map[string]any, opts translate.RequestOptions) (map[string]any, error) {
	if err := responsesbridge.CheckSupportedParams("bedrock", model, chat, converse.SupportedParams(model), opts); err != nil {
		return nil, err
	}
	optional, err := converse.MapParams(model, chat, opts)
	if err != nil {
		return nil, err
	}
	maps.Copy(optional, chatparams.ProviderSpecific(chat))
	return optional, nil
}

// converseResponsesStream translates ConverseStream's events (named by their type; an exception as
// "exception", a broken body as "broken") into the Responses API's.
type converseResponsesStream struct {
	chunks *converse.Stream
	out    *responsesbridge.ChatStream
	roles
}

func (s *converseResponsesStream) Event(name string, data []byte, emit translate.Emit) error {
	payload, status, message := converseEvent(name, data)
	if payload == nil {
		s.out.Fail(emit, status, message)
		return nil
	}
	chunk, err := s.chunks.Chunk(payload)
	if err != nil {
		status, message := converseStreamError(err)
		s.out.Fail(emit, status, message)
		return nil
	}
	if !s.relays(chunk) {
		return nil
	}
	s.out.Chunk(chunk, emit)
	return nil
}

// converseEvent decodes an event of ConverseStream: its payload, or the status and message of the
// error LiteLLM raises for it (an exception, an event that is no JSON object, or the body breaking:
// "broken"), mapped as LiteLLM's exception mapping does.
func converseEvent(name string, data []byte) (map[string]any, int, string) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return nil, http.StatusInternalServerError, "litellm.APIConnectionError: " + converseUndecodable(name, data)
	}
	if name == "broken" {
		// the body broke: the error LiteLLM's stream raises for it, already mapped
		var b converse.BrokenStream
		_ = json.Unmarshal(data, &b)
		status, message := b.Failure()
		return nil, status, message
	}
	if name == "exception" {
		typ, _ := payload["exceptionType"].(string)
		body, _ := payload["body"].(string)
		status, _, message := converse.MapError(converse.StreamException(typ, body))
		return nil, status, message
	}
	return payload, 0, ""
}

// converseUndecodable is the exception Python raises on an event payload LiteLLM's stream cannot
// read: json.loads', or that of looking a key up in another value. JSON cannot hold the NaN or Infinity Python
// reads (LiteLLM relays such an event).
func converseUndecodable(name string, data []byte) string {
	text := string([]rune(string(data))) // each invalid byte becomes U+FFFD
	if err := pyvalue.LoadsError(text); err != nil {
		return err.Error()
	}
	// the stream looks a key up with `in` before dict.get
	switch typ := pyvalue.LoadsType(text); typ {
	case "dict":
	case "list", "str":
		return fmt.Sprintf("'%s' object has no attribute 'get'", typ)
	default:
		return fmt.Sprintf("argument of type '%s' is not iterable", typ)
	}
	return fmt.Sprintf("the Bedrock stream event %q holds NaN or Infinity, which meteor-llm does not relay", name)
}

// converseUpstreamError is LiteLLM's mapping of Bedrock's error response on a Converse call
// (BedrockError(status, response text) through exception_type).
func converseUpstreamError(status int, body string) (int, string) {
	status, _, message := converse.MapError(status, body)
	return status, message
}

// converseStreamError is the status and message of a chunk LiteLLM's Converse stream cannot parse.
func converseStreamError(err error) (int, string) {
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		msg, _ := he.MessageAndFields()
		return he.StatusCode, msg
	}
	return http.StatusInternalServerError, err.Error()
}

func (s *converseResponsesStream) Close(emit translate.Emit) error {
	return s.out.Close(emit)
}

// roles tracks whether a stream has given the assistant's role, for converse.Relays.
type roles struct{ roleGiven bool }

// relays is converse.Relays: whether LiteLLM passes the chunk on to the client's API.
func (r *roles) relays(chunk map[string]any) bool {
	if !converse.Relays(chunk, r.roleGiven) {
		return false
	}
	if choices, ok := chunk["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if delta, ok := choice["delta"].(map[string]any); ok && delta["role"] != nil {
				r.roleGiven = true
			}
		}
	}
	return true
}
