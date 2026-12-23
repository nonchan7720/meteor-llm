package proxy

import (
	"cmp"
	"encoding/json"
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// The model a response names is the one the client asked for, as LiteLLM's proxy restamps it
// (litellm/proxy/common_request_processing.py and proxy_server.py), not the provider's:
//
//   - a response that is not streamed (_override_openai_response_model): its model, if it names one,
//     unless a fallback served the call, the call went to an Azure Model Router, or the request asks
//     for the raw model name; the post-call hooks, the cache and the price see the provider's;
//   - a Responses API or Chat Completions stream (_restamp_streaming_chunk_model): every event or
//     chunk, and the response a Responses event carries, unless the request asks for the raw model
//     name. Once the proxy learns that a fallback served the stream it names the model group of
//     the first fallback, before then the model asked for, or the provider's for a request to an
//     Azure Model Router or with fastest_response. The proxy's own failure event is not restamped;
//   - a Messages API stream (AnthropicStreamModelRestamper): its message_start, always the model
//     asked for, unless the request asks for the raw model name.
//
// The model the client asked for is the request's: LiteLLM's is the one before its
// model_group_alias, which this proxy does not have. On an auto router's call it is the router's
// name, and a fallback one of the group it routed to: LiteLLM's proxy restamps it as any other call.

// returnRawModelName is the metadata key of a request that asks for the provider's model name
// (RETURN_RAW_MODEL_NAME_METADATA_KEY), read from its metadata and litellm_metadata
// (should_return_raw_model_name). An auto router set to (return_raw_model_name) puts it there for
// the calls it routes.
const returnRawModelName = "_complexity_router_return_raw_model_name"

// rawModelName is whether the request, or the auto router that routed it, asks for the provider's
// model name.
func (c *call) rawModelName() bool {
	if c.returnsRaw {
		return true
	}
	for _, k := range []string{"metadata", "litellm_metadata"} {
		if m, ok := c.req.Body[k].(map[string]any); ok && m[returnRawModelName] == true {
			return true
		}
	}
	return false
}

// modelRouter is whether one of the models names an Azure Model Router (is_model_router_call,
// AzureFoundryModelInfo.get_azure_ai_route).
func modelRouter(models ...string) bool {
	for _, m := range models {
		if strings.Contains(m, "agents/") {
			continue
		}
		if l := strings.ToLower(m); strings.Contains(l, "model-router") || strings.Contains(l, "model_router") {
			return true
		}
	}
	return false
}

// publicModel is the model the response of a call that is not streamed names, "" for the one it
// names (see above).
func (c *call) publicModel() string {
	if c.sys != nil || c.servedGroup != "" || c.rawModelName() || modelRouter(c.req.Model, c.deployment.UpstreamModel) {
		return ""
	}
	return c.req.Model
}

// withPublicModel is body, the response the client gets, as it names its public model: nil when it
// is body as it is.
func (c *call) withPublicModel(body map[string]any) map[string]any {
	model := c.publicModel()
	if v, named := body["model"]; !named || model == "" || v == any(model) {
		return nil
	}
	out := maps.Clone(body)
	out["model"] = model
	return out
}

// streamModel is the model the events of a client's stream name.
type streamModel struct {
	// model is the model they name; "" for none (the request asks for the raw model name)
	model string
	// group is the group of the first fallback a stream of the call was opened on: the fallback the
	// first stream took its answer from, whose headers the router gives every event that comes
	// through it, a further fallback's too (_apply_fallback_hidden_params_to_item, which the
	// outermost stream applies last)
	group string
	// fellBack is set once the proxy saw that a fallback served the stream; before then, exempt
	// keeps the provider's model (an Azure Model Router, fastest_response)
	fellBack, exempt bool
	// messages restamps a Messages API stream
	messages *cachereplay.MessagesRestamper
}

// newStreamModel is the model of the stream whose first attempt is first: a fallback's, the proxy
// sees at once (the headers of the response it is handed, _get_streaming_fallback_metadata).
func (c *call) newStreamModel(first router.Result) *streamModel {
	if c.rawModelName() {
		return &streamModel{}
	}
	m := &streamModel{model: c.req.Model,
		exempt: modelRouter(c.req.Model) || jsonvalue.Truthy(c.req.Body["fastest_response"])}
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		m.messages = cachereplay.NewMessagesRestamper(c.req.Model)
	}
	m.opened(first)
	m.servedBy(first)
	return m
}

// opened notes a stream opened on the attempt res.
func (m *streamModel) opened(res router.Result) {
	if m.group == "" && res.Fallbacks > 0 {
		m.group = res.Group
	}
}

// servedBy notes an event of the stream of res, which tells the proxy a fallback served it when one
// did; the proxy keeps the first fallback it learns of.
func (m *streamModel) servedBy(res router.Result) {
	if m.fellBack || m.model == "" || res.Fallbacks == 0 {
		return
	}
	m.fellBack, m.model = true, m.group
}

// translatedModel is the model the events of a translated stream of the attempt res name: on a Chat
// Completions stream, the model its chunks name (see chunkModel); on a Responses API stream, the
// model asked for. A stream the proxy does not restamp (a request for the raw model name,
// fastest_response) names the model LiteLLM's translation names, which is the one it called the
// provider with (see calledModel), but on Azure's Chat Completions, the one its chunks name (but for
// those LiteLLM makes itself: see chatstream.Wrapper.Called). A
// Messages API stream names the model asked for, which the proxy restamps its message_start to, or
// for the raw model name the deployment's, route and all (local_model_name).
func (m *streamModel) translatedModel(c *call, res router.Result) string {
	var model string
	switch c.in.CallType {
	case hook.CallTypeAnthropicMessages:
		if m.model == "" {
			return c.deployment.UpstreamModel
		}
		return c.req.Model
	case hook.CallTypeCompletion:
		model = m.chunkModel(res)
	default:
		model = m.named()
	}
	if model != "" || c.deployment.Provider == llm.ProviderAzure {
		return model
	}
	return calledModel(c.deployment, c.in.CallType)
}

// named is the model the stream names, "" for the provider's.
func (m *streamModel) named() string {
	if m.exempt && !m.fellBack {
		return ""
	}
	return m.model
}

// responsesEvent is the data of a Responses API event of h as the client gets it. Of a fallback's
// events, only response.completed tells the proxy that the fallback served the stream (the one
// event type that keeps the hidden params the router gives them); the response.failed event that
// ends a failed stream is the proxy's own, which it does not restamp.
func (m *streamModel) responsesEvent(h *hop, data []byte) []byte {
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Type == "response.failed" {
		return data
	}
	if ev.Type == "response.completed" {
		m.servedBy(h.result)
	}
	model := m.named()
	if model == "" {
		return data
	}
	return cachereplay.RestampResponsesEvent(data, model)
}

// chunkModel is the model the chunks of a Chat Completions stream of res name, "" for the
// provider's: each chunk of a fallback's stream tells the proxy that the fallback served it.
func (m *streamModel) chunkModel(res router.Result) string {
	m.servedBy(res)
	return m.named()
}

// replayedModel is the model the events of a stream replayed from the cache name, "" for the
// provider's.
func (c *call) replayedModel() string {
	m := c.newStreamModel(router.Result{})
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		return m.model
	}
	return m.named()
}

// replayedBridgeModel is the model the events of a translated stream replayed from the cache name:
// LiteLLM replays the stored chat response through the translation, so it is the one the provider's
// stream names (see translatedModel).
func (c *call) replayedBridgeModel() string {
	return c.newStreamModel(router.Result{}).translatedModel(c, router.Result{})
}

// The model the log's response names is that of the object LiteLLM's call returned, as it stands
// once the proxy restamped what the client gets (litellm_logging.py builds the standard logging
// payload after the response went out):
//
//   - a Chat Completions response, a Responses API response from a provider of that API, and a
//     response served from the cache: the proxy restamps that object in place
//     (_override_openai_response_model), so the log names the public model (see publicModel);
//   - a Messages API response from a provider of that API: the provider's;
//   - a translated response: LiteLLM's own type of it (a chat completion, a Responses API
//     response), which names the provider's model (or, from Converse, the model id it was given),
//     not the one the client's translation names;
//   - a Responses API stream: the model the proxy stamped the client's events with last, which it
//     leaves with the call's logging object (client_facing_stream_model);
//   - a Messages API stream: the model LiteLLM called (see calledModel), not the one the
//     provider's message_start names; translated to Azure's Chat Completions, the model its chunks
//     name, as LiteLLM's stream wrapper keeps it;
//   - a stream replayed from the cache: a Responses API one, the model its events name; a Messages
//     API one, the deployment's model with its provider, which LiteLLM's cache layer is called with;
//   - a Chat Completions stream: the model its chunks name; of one the proxy does not restamp, the
//     first Azure named that differs from its first chunk's (see chatstream.Wrapper.Answered).

// loggedResponseModel is the model the log of a call that is not streamed names, "" for the one
// its response names; upstream is the model the provider's answer named.
func (c *call) loggedResponseModel(upstream string) string {
	switch {
	case c.in.CallType == hook.CallTypeCompletion, c.in.CallType == hook.CallTypeResponses && c.bridge == nil:
		return c.publicModel()
	case c.bridge != nil:
		return c.bridgedModel(upstream)
	}
	return ""
}

// bridgedModel is the model of LiteLLM's own type of a translated answer (see loggedResponseModel):
// the one the provider named ("" for none), but the model id LiteLLM's Converse transformation was
// given, and, for a Messages API call LiteLLM sends to the Responses API, the model it called
// (its Responses API to chat completion transformation names that one).
func (c *call) bridgedModel(named string) string {
	switch {
	case c.deployment.API(c.in.CallType) == llm.ProviderBedrockConverse,
		c.in.CallType == hook.CallTypeAnthropicMessages && c.bridge.path == upstreamPath(hook.CallTypeResponses):
		return calledModel(c.deployment, c.in.CallType)
	}
	return named
}

// calledModel is the model LiteLLM calls d's provider with for a call of ct, without the provider:
// the one its stream wrapper names (CustomStreamWrapper.model), the Converse model id, Azure's
// deployment name.
func calledModel(d llm.Deployment, ct hook.CallType) string {
	switch {
	case d.API(ct) == llm.ProviderBedrockConverse:
		return converseModel(d.UpstreamModel)
	case d.Provider == llm.ProviderAzure:
		return llm.AzureDeploymentName(d.UpstreamModel)
	}
	return d.UpstreamModel
}

// loggedModel is the model the log of the stream h ended names, "" for the one its assembled
// response names.
func (cs *clientStream) loggedModel(h *hop) string {
	c := cs.c
	switch c.in.CallType {
	case hook.CallTypeCompletion:
		if m, ok := h.tr.stream.(loggedModeler); ok {
			return m.LoggedModel()
		}
	case hook.CallTypeResponses:
		if cs.model != nil {
			return cs.model.named()
		}
	case hook.CallTypeAnthropicMessages:
		if !h.bridged() {
			return h.deployment.UpstreamModel
		}
		// the chunks of Azure's Chat Completions name the model LiteLLM's stream wrapper keeps
		return cmp.Or(h.tr.providerModel, calledModel(h.deployment, c.in.CallType))
	}
	return ""
}
