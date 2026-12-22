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
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// responsesConverse serves the Responses API on a Bedrock deployment LiteLLM reaches through
// Converse: its Responses API bridge to Chat Completions, then its Converse transformation.
var responsesConverse = &bridge{
	path:          llm.BedrockConversePath,
	upstreamError: converseUpstreamError,
	request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, map[string]any, error) {
		call, err := newConverseCall(body, upstream, opts)
		return call.request(upstream, opts, err)
	},
	response: func(resp, req map[string]any, model, upstream string) (map[string]any, error) {
		call, err := newConverseCall(req, upstream, answeredRequest)
		if err != nil {
			return nil, err
		}
		chat, err := converse.Response(converseModel(upstream), resp, call.messages, call.optional)
		if err != nil {
			return nil, err
		}
		return responsesbridge.FromChatResponse(chat, req, model), nil
	},
	chat: func(body map[string]any, upstream string) []any {
		call, _ := newConverseCall(body, upstream, answeredRequest)
		return call.messages
	},
	stream: func(req map[string]any, model, upstream string) translate.Stream {
		call, _ := newConverseCall(req, upstream, answeredRequest)
		return &converseResponsesStream{
			chunks: converse.NewStream(converseModel(upstream), call.optional),
			out:    responsesbridge.NewChatStream(req, model),
		}
	},
}

// converseModel is the model id LiteLLM's Converse transformation is given: the deployment's model
// without the converse/ route.
func converseModel(upstream string) string {
	return strings.TrimPrefix(upstream, "converse/")
}

// converseCall is the Chat Completions call LiteLLM makes of a request on its way to Converse: its messages
// and parameters, and those parameters as Converse's optional params. It is the zero value if the request
// cannot be translated.
type converseCall struct {
	messages       []any
	chat, optional map[string]any
}

// request is the call as Converse takes it, with the parameters it is logged with; err is the error the call
// was refused with.
func (c converseCall) request(upstream string, opts translate.RequestOptions, err error) (body, chat map[string]any, _ error) {
	if err != nil {
		return nil, nil, err
	}
	body, err = converse.Request(converseModel(upstream), c.messages, c.optional, opts)
	return body, c.chat, err
}

// newConverseCall is the call of a Responses request.
func newConverseCall(body map[string]any, upstream string, opts translate.RequestOptions) (converseCall, error) {
	messages, chat, err := responsesbridge.ToChatRequest(body, "bedrock", converseModel(upstream))
	if err != nil {
		return converseCall{}, err
	}
	return mappedConverseCall(messages, chat, upstream, opts)
}

func mappedConverseCall(messages []any, chat map[string]any, upstream string, opts translate.RequestOptions) (converseCall, error) {
	asked := maps.Clone(chat) // the mapping takes out what it drops
	optional, err := converseOptional(converseModel(upstream), chat, opts)
	if err != nil {
		return converseCall{}, err
	}
	return converseCall{messages: messages, chat: asked, optional: optional}, nil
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
	failures
}

func (s *converseResponsesStream) Event(name string, data []byte, emit translate.Emit) error {
	payload, err := converseEvent(name, data)
	if err == nil {
		payload, err = s.chunks.Chunk(payload)
	}
	if err != nil {
		status, message := s.record(err)
		s.out.Fail(emit, status, message)
		return nil
	}
	chunk := payload
	if !s.relays(chunk) {
		return nil
	}
	s.out.Chunk(chunk, emit)
	return nil
}

// converseEvent decodes an event of ConverseStream: its payload, or the error it fails the call with
// (an exception, an event that is no JSON object, or the body breaking: "broken"), with the status
// and class of LiteLLM's exception mapping.
func converseEvent(name string, data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil || payload == nil {
		return nil, translate.Internal(converseUndecodable(name, data))
	}
	if name == "broken" {
		var b converse.BrokenStream
		_ = json.Unmarshal(data, &b)
		return nil, b.Failure()
	}
	if name == "exception" {
		typ, _ := payload["exceptionType"].(string)
		body, _ := payload["body"].(string)
		// LiteLLM raises a BedrockError, which reaches its logs and router unmapped
		status, _, message := converse.MapError(converse.StreamException(typ, body))
		return nil, &hook.HTTPError{StatusCode: status, Class: "BedrockError", Detail: message}
	}
	return payload, nil
}

// converseUndecodable says why an event payload of ConverseStream is no JSON object (LiteLLM fails
// such a stream with a 500, as a connection error).
func converseUndecodable(name string, data []byte) string {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Sprintf("the Bedrock stream event %q is not valid JSON: %v", name, err)
	}
	if dec.More() {
		return fmt.Sprintf("the Bedrock stream event %q is not valid JSON: it holds more than one value", name)
	}
	return fmt.Sprintf("the Bedrock stream event %q is a JSON %s, not an object", name, jsonvalue.JSONType(v))
}

// converseUpstreamError is LiteLLM's mapping of Bedrock's error response on a Converse call
// (BedrockError(status, response text) through exception_type).
func converseUpstreamError(status int, body string) (int, string, string) {
	return converse.MapError(status, body)
}

// failures keeps the error a Converse stream failed with, for the log: the client's failure event
// carries only its status and message, not the LiteLLM exception class.
type failures struct{ failure error }

// record keeps err (an error that is none of the translation's is a 500) and returns the status
// and message the client's failure event carries.
func (f *failures) record(err error) (int, string) {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		he = &hook.HTTPError{StatusCode: http.StatusInternalServerError, Detail: err.Error()}
	}
	if f.failure == nil {
		f.failure = he
	}
	msg, _ := he.MessageAndFields()
	return he.StatusCode, msg
}

// Failure is the error the stream failed with, nil if it did not.
func (f *failures) Failure() error { return f.failure }

func (s *converseResponsesStream) Close(emit translate.Emit) error {
	return s.out.Close(emit)
}

// ChatCompletion is the chat response the stream assembled.
func (s *converseResponsesStream) ChatCompletion() map[string]any { return s.out.ChatCompletion() }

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
