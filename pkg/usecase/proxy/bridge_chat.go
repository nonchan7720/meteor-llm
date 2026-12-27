package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azurechat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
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
		Levels:     effortlevels.Of(d),
	}
	return chatCompletions{
		path: llm.AzureChatPath,
		request: func(messages []any, params map[string]any, drop bool) (chatCall, error) {
			o := opts
			o.DropParams = drop
			c, err := azurechat.Request(deployment, messages, params, o)
			return chatCall(c), err
		},
		response:    azurechat.Response,
		mapError:    azurechat.MapError,
		streamChunk: azurechat.StreamChunk,
	}.bridge()
}

// chatOpenAI serves the Chat Completions API on an OpenAI deployment: LiteLLM's OpenAI Chat
// Completions transformation, which depends on the deployment's base_model.
var chatOpenAI = &bridge{path: llm.OpenAIChatPath, bind: openAIChatCompletionBridge}

// openAIChatCompletionBridge is chatOpenAI bound to the deployment d.
func openAIChatCompletionBridge(d llm.Deployment) *bridge {
	model := d.UpstreamModel
	opts := openaichat.Options{BaseModel: strings.TrimPrefix(d.BaseModel, string(llm.ProviderOpenAI)+"/"), Levels: effortlevels.Of(d)}
	return chatCompletions{
		path: llm.OpenAIChatPath,
		request: func(messages []any, params map[string]any, drop bool) (chatCall, error) {
			o := opts
			o.DropParams = drop
			c, err := openaichat.Request(model, messages, params, o)
			return chatCall(c), err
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
	// request is what the provider is sent for the call's messages and params
	request  func(messages []any, params map[string]any, drop bool) (chatCall, error)
	response func(resp map[string]any, jsonMode bool) (map[string]any, error)
	// mapError is LiteLLM's exception mapping of the provider's errors
	mapError func(status int, body string) (int, string, string)
	// streamChunk is a chunk of the provider's stream as LiteLLM's model parses it
	streamChunk func(map[string]any) map[string]any
}

// chatCall is a provider's own request: its body, whether it asks for the response format as a tool (JSON
// mode), and the parameters the levels of its deployment have settled (nil when it declares none).
type chatCall struct {
	Body      map[string]any
	JSONMode  bool
	Reasoning map[string]any
}

func (a chatCompletions) bridge() *bridge {
	call := func(body map[string]any, ro translate.RequestOptions) (chatCall, []any, error) {
		messages, params := chatSplit(body)
		c, err := a.request(messages, params, ro.DropParams)
		return c, messages, err
	}
	return &bridge{
		path:          a.path,
		upstreamError: a.mapError,
		reportedTotal: chatReportedTotal,
		// LiteLLM prices the call by the model the provider says served it (an Azure deployment's
		// name is the user's own), and logs the api_base its client was given
		answeredModel: func(resp map[string]any) string { m, _ := resp["model"].(string); return m },
		logsAPIBase:   true,
		request: func(body map[string]any, _ string, ro translate.RequestOptions) (map[string]any, map[string]any, error) {
			c, _, err := call(body, ro)
			return c.Body, c.Reasoning, err
		},
		response: func(resp, req map[string]any, _, _ string) (map[string]any, error) {
			c, _, err := call(req, answeredRequest)
			if err != nil {
				return nil, err
			}
			out, err := a.response(resp, c.JSONMode)
			if err != nil {
				return nil, err
			}
			return chatExplicitNulls(out, resp), nil
		},
		chat: func(body map[string]any, _ string) []any {
			_, messages, _ := call(body, answeredRequest)
			return messages
		},
		stream: func(req map[string]any, model, upstream string) translate.Stream {
			return &chatRelay{out: newChatOut(req, model, upstream), mapError: a.mapError, streamChunk: a.streamChunk}
		},
	}
}

// chatConverse serves the Chat Completions API on a Bedrock deployment LiteLLM reaches through
// Converse: its Converse transformation.
var chatConverse = &bridge{path: llm.BedrockConversePath, bind: chatConverseBridge}

func chatConverseBridge(d llm.Deployment) *bridge {
	answered := answeredBy(d)
	return &bridge{
		path:          llm.BedrockConversePath,
		upstreamError: converseUpstreamError,
		request: func(body map[string]any, upstream string, opts translate.RequestOptions) (map[string]any, map[string]any, error) {
			messages, optional, settled, err := converseChatCall(body, upstream, opts)
			if err != nil {
				return nil, nil, err
			}
			req, err := converse.Request(converseModel(upstream), messages, optional, opts)
			return req, settled, hook.RefusedAt(hook.RefusedUnsent, err)
		},
		response: func(resp, req map[string]any, _, upstream string) (map[string]any, error) {
			messages, optional, _, err := converseChatCall(req, upstream, answered)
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
			_, optional, _, err := converseChatCall(req, upstream, answered)
			if err != nil {
				optional = map[string]any{}
			}
			return &converseChatStream{chunks: converse.NewStream(converseModel(upstream), optional), out: newChatOut(req, model, converseModel(upstream))}
		},
	}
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
func converseChatCall(body map[string]any, upstream string, opts translate.RequestOptions) (messages []any, optional, settled map[string]any, err error) {
	messages, params := chatSplit(body)
	if err := settleEffort(converseModel(upstream), params, opts); err != nil {
		return nil, nil, nil, err
	}
	if opts.Levels != nil {
		settled = effortlevels.Reasoning(params)
	}
	optional, err = converseOptional(converseModel(upstream), params, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	return messages, optional, settled, nil
}

// chatOut writes the client's Chat Completions stream as LiteLLM's proxy does
// (async_data_generator): each chunk as a data event, shaped as its stream wrapper shapes it
// (chatstream), then the stream's usage and [DONE]; a failure as a data event of its error, then
// [DONE].
type chatOut struct {
	chunks *chatstream.Wrapper
	ended  bool
}

// newChatOut is the client's stream of a call of the client's body req, which names model, "" for the
// provider's; called is the one LiteLLM calls the provider with.
func newChatOut(req map[string]any, model, called string) chatOut {
	chunks := chatstream.New(model, chatstream.AskedUsage(req))
	chunks.Called = called
	return chatOut{chunks: chunks}
}

func (o *chatOut) chunk(chunk map[string]any, emit translate.Emit) {
	if o.ended {
		return
	}
	chunk, ok := o.chunks.Chunk(chunk)
	if !ok {
		return
	}
	o.emit(emit, "", chunk)
}

func (o *chatOut) emit(emit translate.Emit, name string, chunk map[string]any) {
	data, err := translate.Marshal(chunk)
	if err != nil {
		return
	}
	emit(name, data)
}

func (o *chatOut) fail(emit translate.Emit, status int, message string) {
	if o.ended {
		return
	}
	data, _ := translate.Marshal(chatError(status, message))
	emit("", data)
	o.ended = true
	emit("", chatDone)
}

// done ends the stream with its usage, which the proxy reads whether the client gets it or not.
func (o *chatOut) done(emit translate.Emit) {
	if o.ended {
		return
	}
	o.ended = true
	if chunk, sent, ok := o.chunks.Usage(); ok {
		name := translate.Unsent
		if sent {
			name = ""
		}
		o.emit(emit, name, chunk)
	}
	emit("", chatDone)
}

// decodeChunk is a chunk of a Chat Completions stream, false for an event with none ([DONE], an
// empty event).
func decodeChunk(data []byte) (map[string]any, bool, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, chatDone) {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var chunk map[string]any
	if err := dec.Decode(&chunk); err != nil || chunk == nil {
		return nil, false, translate.Internal("the provider sent a stream chunk that is not a JSON object: " + string(data))
	}
	return chunk, true, nil
}

// chatRelay relays a provider's Chat Completions stream (server-sent events of chunks, ended by
// [DONE]) as LiteLLM's stream wrapper passes it on; an error in the stream ends it with an error.
type chatRelay struct {
	out         chatOut
	mapError    func(status int, body string) (int, string, string)
	streamChunk func(map[string]any) map[string]any
	// answered is the model the chunks name
	answered string
	failures
}

// AnsweredModel is the model the provider's chunks named.
func (s *chatRelay) AnsweredModel() string { return s.answered }

// LoggedModel is the model the log of a stream that is not restamped names, "" for one that is.
func (s *chatRelay) LoggedModel() string { return s.out.chunks.Answered() }

func (s *chatRelay) Event(_ string, data []byte, emit translate.Emit) error {
	chunk, ok, err := decodeChunk(data)
	if err != nil {
		s.failWith(emit, err)
		return nil
	}
	if !ok {
		return nil
	}
	if e, ok := chunk["error"]; ok && e != nil {
		// the openai SDK raises an APIError of the event's error, which has no status
		raw, _ := json.Marshal(chunk)
		status, class, message := s.mapError(http.StatusInternalServerError, string(raw))
		s.failWith(emit, &hook.HTTPError{StatusCode: status, Class: class, Detail: message})
		return nil
	}
	if m, _ := chunk["model"].(string); m != "" {
		s.answered = m
	}
	s.out.chunk(s.streamChunk(chunk), emit)
	return nil
}

func (s *chatRelay) failWith(emit translate.Emit, err error) {
	status, message := s.record(err)
	s.out.fail(emit, status, message)
}

// Fail ends the client's stream with the error of status and message.
func (s *chatRelay) Fail(emit translate.Emit, status int, message string) error {
	s.out.fail(emit, status, message)
	return nil
}

func (s *chatRelay) Close(emit translate.Emit) error {
	s.out.done(emit)
	return nil
}

// converseChatStream translates ConverseStream's events into Chat Completions chunks, as LiteLLM's
// converse_chunk_parser and stream wrapper do.
type converseChatStream struct {
	chunks *converse.Stream
	out    chatOut
	roles
	failures
}

func (s *converseChatStream) Event(name string, data []byte, emit translate.Emit) error {
	payload, err := converseEvent(name, data)
	if err == nil {
		payload, err = s.chunks.Chunk(payload)
	}
	if err != nil {
		s.failWith(emit, err)
		return nil
	}
	if !s.relays(payload) {
		return nil
	}
	s.out.chunk(payload, emit)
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
	s.out.done(emit)
	return nil
}
