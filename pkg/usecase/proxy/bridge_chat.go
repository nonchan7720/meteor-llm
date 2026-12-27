package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azurechat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/openaichat"
)

// The Chat Completions API (POST /v1/chat/completions) is litellm.completion's own: LiteLLM sends it
// to every provider through that provider's chat transformation, so each deployment's API has a
// bridge here, OpenAI's included.

// chatAzure serves the Chat Completions API on an Azure deployment: LiteLLM's Azure Chat
// Completions transformation. What it sends depends on the deployment (its api_version and
// base_model), so the bridge is bound to each.
var chatAzure = &bridge{path: llm.AzureChatPath, bind: azureChatCompletionBridge}

// chatSplit is a Chat Completions body as litellm.completion takes it: its messages, and the other
// parameters (the model aside). Its metadata is the proxy's own there, not the provider's; a stream
// is asked for its usage, which the proxy keeps from the client unless it asked too
// (stream_usage_tracking_updates).
func chatSplit(body map[string]any) ([]any, map[string]any) {
	messages, _ := jsonvalue.Array(body["messages"])
	params := maps.Clone(body)
	delete(params, "messages")
	delete(params, "model")
	delete(params, "metadata")
	for _, k := range proxyOnlyFields {
		delete(params, k)
	}
	if params["stream"] == true {
		params["stream_options"] = callback.ChatStreamOptions(params["stream_options"])
	}
	return messages, params
}

// azureChatCompletionBridge is chatAzure bound to the deployment d.
func azureChatCompletionBridge(d llm.Deployment) *bridge {
	// the deployment as LiteLLM's model names it: with its routing prefixes (o_series/,
	// gpt5_series/), which pick its family
	deployment := d.UpstreamModel
	opts := azurechat.Options{
		// map_openai_params reads api_version, else AZURE_API_VERSION, else its default
		APIVersion: cmp.Or(d.Azure.APIVersion, d.Azure.EnvAPIVersion),
		BaseModel:  strings.TrimPrefix(d.BaseModel, string(llm.ProviderAzure)+"/"),
	}
	return chatCompletions{
		path: llm.AzureChatPath,
		request: func(messages []any, params map[string]any, drop bool) (map[string]any, bool, error) {
			o := opts
			o.DropParams = drop
			c, err := azurechat.Request(deployment, messages, params, o)
			return c.Body, c.JSONMode, err
		},
		response:    azurechat.Response,
		mapError:    azurechat.MapError,
		streamChunk: azurechat.StreamChunk,
		streamError: azurechat.MapStreamError,
	}.bridge()
}

// chatOpenAI serves the Chat Completions API on an OpenAI deployment: LiteLLM's OpenAI Chat
// Completions transformation, which depends on the deployment's base_model.
var chatOpenAI = &bridge{path: llm.OpenAIChatPath, bind: openAIChatCompletionBridge}

// openAIChatCompletionBridge is chatOpenAI bound to the deployment d.
func openAIChatCompletionBridge(d llm.Deployment) *bridge {
	model := d.UpstreamModel
	opts := openaichat.Options{BaseModel: strings.TrimPrefix(d.BaseModel, string(llm.ProviderOpenAI)+"/")}
	return chatCompletions{
		path: llm.OpenAIChatPath,
		request: func(messages []any, params map[string]any, drop bool) (map[string]any, bool, error) {
			o := opts
			o.DropParams = drop
			c, err := openaichat.Request(model, messages, params, o)
			return c.Body, c.JSONMode, err
		},
		response:    openaichat.Response,
		mapError:    openaichat.MapError,
		streamChunk: openaichat.StreamChunk,
	}.bridge()
}

// chatCompletions is a provider's own Chat Completions API (Azure's, OpenAI's), which LiteLLM
// reaches through that provider's transformation of the call.
type chatCompletions struct {
	path string
	// request is the provider's body for the call's messages and params, and whether it asks for
	// the response format as a tool (JSON mode)
	request  func(messages []any, params map[string]any, drop bool) (map[string]any, bool, error)
	response func(resp map[string]any, jsonMode bool) (map[string]any, error)
	// mapError is LiteLLM's exception mapping of the provider's errors
	mapError func(status int, body string) (int, string, string)
	// streamChunk is a chunk of the provider's stream as LiteLLM's model parses it
	streamChunk func(map[string]any) map[string]any
	// streamError is what LiteLLM's proxy answers the client with for an error in the stream of that code
	// and message; nil for a provider whose it does not map
	streamError func(code, message string) (status int, class, mapped string)
}

func (a chatCompletions) bridge() *bridge {
	call := func(body map[string]any, ro translate.RequestOptions) (map[string]any, bool, []any, error) {
		messages, params := chatSplit(body)
		req, jsonMode, err := a.request(messages, params, ro.DropParams)
		return req, jsonMode, messages, err
	}
	return &bridge{
		path:          a.path,
		upstreamError: a.mapError,
		reportedTotal: chatReportedTotal,
		// LiteLLM prices the call by the model the provider says served it (an Azure deployment's
		// name is the user's own), and logs the api_base its client was given
		answeredModel: func(resp map[string]any) string { m, _ := resp["model"].(string); return m },
		logsAPIBase:   true,
		request: func(body map[string]any, _ string, ro translate.RequestOptions) (map[string]any, error) {
			req, _, _, err := call(body, ro)
			return req, err
		},
		response: func(resp, req map[string]any, _, _ string) (map[string]any, error) {
			_, jsonMode, _, err := call(req, answeredRequest)
			if err != nil {
				return nil, err
			}
			out, err := a.response(resp, jsonMode)
			if err != nil {
				return nil, err
			}
			return chatExplicitNulls(out, resp), nil
		},
		chat: func(body map[string]any, _ string) []any {
			_, _, messages, _ := call(body, answeredRequest)
			return messages
		},
		stream: func(req map[string]any, model, _ string) translate.Stream {
			return &chatRelay{out: newChatOut(req, model), streamChunk: a.streamChunk, streamError: a.streamError}
		},
	}
}

// chatConverse serves the Chat Completions API on a Bedrock deployment LiteLLM reaches through
// Converse: its Converse transformation.
var chatConverse = &bridge{
	path:          llm.BedrockConversePath,
	upstreamError: converseUpstreamError,
	request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, error) {
		messages, optional, err := converseChatCall(body, upstream, opts)
		if err != nil {
			return nil, err
		}
		return converse.Request(converseModel(upstream), messages, optional, opts)
	},
	response: func(resp, req map[string]any, _, upstream string) (map[string]any, error) {
		messages, optional, err := converseChatCall(req, upstream, answeredRequest)
		if err != nil {
			return nil, err
		}
		return converse.Response(converseModel(upstream), resp, messages, optional)
	},
	chat: func(body map[string]any, _ string) []any {
		messages, _ := chatSplit(body)
		return messages
	},
	stream: func(req map[string]any, model, upstream string) translate.Stream {
		_, optional, err := converseChatCall(req, upstream, answeredRequest)
		if err != nil {
			optional = map[string]any{}
		}
		return &converseChatStream{chunks: converse.NewStream(converseModel(upstream), optional), out: newChatOut(req, model)}
	},
}

// chatExplicitNulls is out, the ModelResponse of the provider's answer resp, as LiteLLM's proxy
// answers with it: the fields the answer set are kept though they are null (a choice's logprobs, a
// message's refusal, a tool-calling message's content), and each choice has its
// provider_specific_fields, empty when there are none.
func chatExplicitNulls(out, resp map[string]any) map[string]any {
	raw, _ := jsonvalue.Array(resp["choices"])
	choices, _ := jsonvalue.Array(out["choices"])
	for i, c := range choices {
		choice, ok := jsonvalue.Object(c)
		if !ok {
			continue
		}
		if _, ok := choice["provider_specific_fields"]; !ok {
			choice["provider_specific_fields"] = map[string]any{}
		}
		if i >= len(raw) {
			continue
		}
		rc, _ := jsonvalue.Object(raw[i])
		if v, ok := rc["logprobs"]; ok && v == nil {
			choice["logprobs"] = nil
		}
		rm, _ := jsonvalue.Object(rc["message"])
		msg, ok := jsonvalue.Object(choice["message"])
		if !ok {
			continue
		}
		for _, k := range []string{"content", "refusal", "function_call", "tool_calls", "audio"} {
			if v, ok := rm[k]; ok && v == nil {
				if _, set := msg[k]; !set {
					msg[k] = nil
				}
			}
		}
	}
	return out
}

// converseChatCall is a Chat Completions body's messages and the Converse optional params of its
// parameters.
func converseChatCall(body map[string]any, upstream string, opts translate.RequestOptions) ([]any, map[string]any, error) {
	messages, params := chatSplit(body)
	optional, err := converseOptional(converseModel(upstream), params, opts)
	if err != nil {
		return nil, nil, err
	}
	return messages, optional, nil
}

// chatOut writes the client's Chat Completions stream as LiteLLM's proxy does
// (async_data_generator): each chunk as a data event, shaped as its stream wrapper shapes it
// (chatstream), then the stream's usage and [DONE]; a failure as a data event of its error, then
// [DONE].
type chatOut struct {
	chunks *chatstream.Wrapper
	ended  bool
}

// newChatOut is the client's stream of a call of the client's body req, which names model.
func newChatOut(req map[string]any, model string) chatOut {
	return chatOut{chunks: chatstream.New(model, chatstream.AskedUsage(req))}
}

// chunk writes chunk, which read notes if LiteLLM's wrapper gives it.
func (o *chatOut) chunk(chunk map[string]any, read *chatReading, emit translate.Emit) {
	if o.ended {
		return
	}
	chunk, to := o.chunks.Chunk(chunk)
	switch to {
	case chatstream.Dropped:
		return
	case chatstream.Sent:
		o.emit(emit, "", chunk)
	case chatstream.Held:
		o.emit(emit, translate.Unsent, chunk)
	}
	read.kept = true
}

func (o *chatOut) emit(emit translate.Emit, name string, chunk map[string]any) {
	data, err := translate.Marshal(chunk)
	if err != nil {
		return
	}
	emit(name, data)
}

func (o *chatOut) fail(emit translate.Emit, status int, message string) {
	o.raise(emit, &hook.ServiceError{StatusCode: status, Message: message})
}

// raise ends the stream with the error e.
func (o *chatOut) raise(emit translate.Emit, e *hook.ServiceError) {
	if o.ended {
		return
	}
	event := chatError(e.StatusCode, e.Message)
	if detail, ok := event["error"].(map[string]any); ok {
		detail["type"] = cmp.Or(e.Type, openAIErrorType(e.StatusCode))
		if e.Param != "" {
			detail["param"] = e.Param
		}
		if len(e.Fields) > 0 {
			detail["provider_specific_fields"] = e.Fields
		}
	}
	data, _ := translate.Marshal(event)
	emit("", data)
	o.ended = true
	emit("", chatDone)
}

// done ends the stream as LiteLLM's wrapper does once the provider's did: with the chunk that finishes
// it, if none did, and its usage, which the proxy reads whether the client gets it or not. read is what
// was read of the stream: LiteLLM counts the usage the provider did not report.
func (o *chatOut) done(read *chatReading, emit translate.Emit) {
	if o.ended {
		return
	}
	if chunk, ok := o.chunks.Finish(); ok {
		o.emit(emit, "", chunk)
	}
	o.ended = true
	if u := read.counted(); u != nil {
		o.chunks.Count(int64(u.Prompt), int64(u.Completion), completionDetails(u))
	}
	chunk, sent := o.chunks.Usage()
	name := translate.Unsent
	if sent {
		name = ""
	}
	o.emit(emit, name, chunk)
	emit("", chatDone)
}

// decodeChunk is a chunk of a Chat Completions stream as the openai SDK reads it, false for an event
// with none ([DONE], an empty event). It raises data that is no JSON, and an event with an error, whose
// APIError has no status and has the error as its Body; LiteLLM maps neither to a failure of the provider's.
func decodeChunk(data []byte) (map[string]any, bool, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, chatDone) {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var chunk map[string]any
	if err := dec.Decode(&chunk); err != nil || chunk == nil {
		return nil, false, &hook.ServiceError{
			Service: "openai SDK", StatusCode: http.StatusInternalServerError, Class: "JSONDecodeError", Unmapped: true,
			Message: "the provider sent a stream chunk that is not a JSON object: " + string(data),
		}
	}
	if raised := chunk["error"]; jsonvalue.Truthy(raised) {
		body, _ := jsonvalue.Object(raised)
		param, _ := body["param"].(string)
		return nil, false, &hook.ServiceError{
			Service: "openai SDK", StatusCode: http.StatusInternalServerError, Class: "APIError", Unmapped: true,
			Code: errorCodeText(body["code"]), Message: cmp.Or(jsonvalue.TextOr(body["message"], ""), "An error occurred during streaming"),
			Param: relayableText(param), Fields: errorExtras(body),
		}
	}
	return chunk, true, nil
}

// relayableText is a text of an error the client gets (_relayable_text): Python's None is none.
func relayableText(s string) string {
	if s = strings.TrimSpace(s); s == "None" {
		return ""
	}
	return s
}

// errorExtras are the provider_specific_fields the client gets of a provider's error object
// (_error_body_provider_specific_fields): those it declares, else its fields OpenAI's have none of and its
// code, unless that is a status; the code alone of an error without a message. nil for none.
func errorExtras(body map[string]any) map[string]any {
	if declared, ok := jsonvalue.Object(body["provider_specific_fields"]); ok {
		return declared
	}
	_, described := body["message"].(string)
	extras := map[string]any{}
	for k, v := range body {
		switch k {
		case "object", "message", "type", "param", "provider_specific_fields":
		case "code":
			if (reportedError{code: errorCodeText(v)}).named() {
				extras[k] = v
			}
		default:
			if described {
				extras[k] = v
			}
		}
	}
	if len(extras) == 0 {
		return nil
	}
	return extras
}

// chatRelay relays a provider's Chat Completions stream (server-sent events of chunks, ended by
// [DONE]) as LiteLLM's stream wrapper passes it on; an error in the stream ends it with an error.
type chatRelay struct {
	out         chatOut
	streamChunk func(map[string]any) map[string]any
	streamError func(code, message string) (int, string, string)
	// model is the model the chunks name
	model string
	// raised is the exception LiteLLM's proxy answers the client with for the failure of the stream, which
	// it logs as the openai SDK raised it
	raised *hook.ServiceError
	roles
	failures
	chatReading
}

// AnsweredModel is the model the provider's chunks named.
func (s *chatRelay) AnsweredModel() string { return s.model }

func (s *chatRelay) Event(_ string, data []byte, emit translate.Emit) error {
	chunk, ok, err := decodeChunk(data)
	if err != nil {
		_, _ = s.record(err)
		s.raised = s.raise(err, data)
		s.out.raise(emit, s.raised)
		return nil
	}
	if !ok {
		return nil
	}
	if m, _ := chunk["model"].(string); m != "" {
		s.model = m
	}
	chunk = s.streamChunk(chunk)
	s.answered = true
	s.see(chunk, s.relays(chunk))
	s.out.chunk(chunk, &s.chatReading, emit)
	return nil
}

// raise is the exception the client gets for err, which decodeChunk raised for the event data.
func (s *chatRelay) raise(err error, data []byte) *hook.ServiceError {
	se, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || se.Class != "APIError" || s.streamError == nil {
		return se
	}
	raised := *se
	raised.StatusCode, raised.Class, raised.Message = s.streamError(se.Code, se.Message)
	if raised.StatusCode == http.StatusInternalServerError {
		return &raised
	}
	var body struct {
		Error struct {
			Type any `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &body)
	if typ, _ := body.Error.Type.(string); errorTypeShape.MatchString(typ) {
		raised.Type = typ
	}
	if raised.Class == "ContentPolicyViolationError" {
		raised.Body = data
		azureError(&raised)
	}
	return &raised
}

// errorTypeShape is the type of an error LiteLLM's proxy passes on (_OPENAI_ERROR_TYPE_SHAPE).
var errorTypeShape = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Raised is the exception the client gets for the failure of the stream, nil for the failure itself.
func (s *chatRelay) Raised() *hook.ServiceError { return s.raised }

// Fail ends the client's stream with the error of status and message.
func (s *chatRelay) Fail(emit translate.Emit, status int, message string) error {
	s.out.fail(emit, status, message)
	return nil
}

func (s *chatRelay) Close(emit translate.Emit) error {
	s.out.done(&s.chatReading, emit)
	return nil
}

// converseChatStream translates ConverseStream's events into Chat Completions chunks, as LiteLLM's
// converse_chunk_parser and stream wrapper do.
type converseChatStream struct {
	chunks *converse.Stream
	out    chatOut
	// over is set once the stream is read no further
	over bool
	roles
	failures
	chatReading
}

func (s *converseChatStream) Event(name string, data []byte, emit translate.Emit) error {
	if s.over {
		return nil
	}
	chunk, over, err := s.readConverse(s.chunks, name, data)
	switch {
	case over:
		s.over = true
		return nil
	case err != nil:
		s.failWith(emit, err)
		return nil
	}
	s.see(chunk, s.relays(chunk))
	s.out.chunk(chunk, &s.chatReading, emit)
	return nil
}

func (s *converseChatStream) failWith(emit translate.Emit, err error) {
	status, message := s.record(err)
	s.out.fail(emit, status, message)
}

// Fail ends the client's stream with the error of status and message.
func (s *converseChatStream) Fail(emit translate.Emit, status int, message string) error {
	s.out.fail(emit, status, message)
	return nil
}

func (s *converseChatStream) Close(emit translate.Emit) error {
	s.out.done(&s.chatReading, emit)
	return nil
}
