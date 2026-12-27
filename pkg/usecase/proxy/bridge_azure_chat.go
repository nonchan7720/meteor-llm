package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/azurechat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatstream"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messageschat"
)

// messagesAzureChat serves the Messages API on an Azure deployment as LiteLLM does (azure is none of
// its RESPONSES_API_PROVIDERS): its Messages to Chat Completions adapter, then its Azure Chat
// Completions transformation. What it sends depends on the deployment (its api_version and
// base_model), so the bridge is bound to each.
var messagesAzureChat = &bridge{path: llm.AzureChatPath, bind: azureChatBridge}

// azureChatBridge is messagesAzureChat bound to the deployment d.
func azureChatBridge(d llm.Deployment) *bridge {
	// the deployment as LiteLLM's model names it: with its routing prefixes (o_series/,
	// gpt5_series/), which pick its family
	deployment := d.UpstreamModel
	opts := azurechat.Options{
		// map_openai_params reads api_version, else AZURE_API_VERSION, else its default
		APIVersion: cmp.Or(d.Azure.APIVersion, d.Azure.EnvAPIVersion),
		BaseModel:  strings.TrimPrefix(d.BaseModel, string(llm.ProviderAzure)+"/"),
		Levels:     effortlevels.Of(d),
	}
	call := func(body map[string]any, ro translate.RequestOptions) (c azurechat.Call, messages []any, chat map[string]any, err error) {
		messages, chat, err = messageschat.RequestToChat(body, string(llm.ProviderAzure)+"/"+deployment, ro)
		if err != nil {
			return azurechat.Call{}, nil, nil, hook.RefusedAt(hook.RefusedBeforeProvider, err)
		}
		o := opts
		o.DropParams = ro.DropParams
		c, err = azurechat.Request(deployment, messages, chat, o)
		if c.Reasoning != nil {
			effortlevels.Log(chat, c.Reasoning)
		}
		return c, messages, chat, err
	}
	return &bridge{
		path:          llm.AzureChatPath,
		upstreamError: azurechat.MapError,
		chatUsage:     azureChatUsage,
		// LiteLLM prices an Azure call by the model Azure says served it (the deployment's name is
		// the user's own), and logs the api_base its client was given
		answeredModel: func(resp map[string]any) string { m, _ := resp["model"].(string); return m },
		logsAPIBase:   true,
		request: func(body map[string]any, _ string, ro translate.RequestOptions) (map[string]any, map[string]any, error) {
			c, _, chat, err := call(body, ro)
			return c.Body, chat, err
		},
		response: func(resp, req map[string]any, model, _ string) (map[string]any, error) {
			c, _, _, err := call(req, answeredRequest)
			if err != nil {
				return nil, err
			}
			chat, err := azurechat.Response(resp, c.JSONMode)
			if err != nil {
				return nil, err
			}
			return messageschat.ResponseFromChat(chat, req, model)
		},
		chat: func(body map[string]any, _ string) []any {
			_, messages, _, _ := call(body, answeredRequest)
			return messages
		},
		stream: func(req map[string]any, model, _ string) translate.Stream {
			return &azureChatMessagesStream{out: messageschat.NewStreamWrapper(req, model)}
		},
	}
}

// azureChatUsage is the usage Azure's response reports; details it left empty are none (Usage).
func azureChatUsage(resp map[string]any) map[string]any {
	reported, _ := resp["usage"].(map[string]any)
	usage := maps.Clone(reported)
	for _, k := range []string{"prompt_tokens_details", "completion_tokens_details"} {
		if d, ok := usage[k].(map[string]any); ok && len(d) == 0 {
			delete(usage, k)
		}
	}
	return usage
}

// chatReportedTotal is the total of tokens a Chat Completions answer reports (usage.total_tokens).
func chatReportedTotal(resp map[string]any) int {
	usage, _ := resp["usage"].(map[string]any)
	switch v := usage["total_tokens"].(type) {
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case float64:
		return int(v)
	}
	return 0
}

// azureChatMessagesStream translates Azure's Chat Completions stream (server-sent events of chunks,
// ended by [DONE]) into the Messages API's; an error in the stream ends it with an error event.
type azureChatMessagesStream struct {
	out    *messageschat.StreamWrapper
	failed bool
	// model is the model the chunks name
	model string
	usage chatstream.Usage
	failures
}

// AnsweredModel is the model Azure's chunks named.
func (s *azureChatMessagesStream) AnsweredModel() string { return s.model }

// ChatUsage is the usage Azure's chunks reported.
func (s *azureChatMessagesStream) ChatUsage() map[string]any {
	usage, _ := s.usage.Final()
	return usage
}

func (s *azureChatMessagesStream) Event(_ string, data []byte, emit translate.Emit) error {
	data = bytes.TrimSpace(data)
	if s.failed || len(data) == 0 || string(data) == "[DONE]" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var chunk map[string]any
	if err := dec.Decode(&chunk); err != nil || chunk == nil {
		s.fail(emit, translate.Internal("Azure sent a stream chunk that is not a JSON object: "+string(data)))
		return nil
	}
	if e, ok := chunk["error"]; ok && e != nil {
		// the openai SDK raises an APIError of the event's error, which has no status
		raw, _ := json.Marshal(chunk)
		status, class, message := azurechat.MapError(http.StatusInternalServerError, string(raw))
		s.fail(emit, &hook.HTTPError{StatusCode: status, Class: class, Detail: message})
		return nil
	}
	if m, _ := chunk["model"].(string); m != "" {
		// the last chunk's model, as LiteLLM's stream wrapper keeps it (its usage chunk names the
		// deployment's when Azure names none)
		s.model = m
	}
	if usage, ok := chunk["usage"].(map[string]any); ok {
		s.usage.Add(usage)
	}
	return s.out.Chunk(azurechat.StreamChunk(chunk), emit)
}

func (s *azureChatMessagesStream) fail(emit translate.Emit, err error) {
	status, message := s.record(err)
	s.failed = true
	data, _ := json.Marshal(messagesbridge.AnthropicError(status, message))
	emit("error", data)
}

func (s *azureChatMessagesStream) Close(emit translate.Emit) error {
	if s.failed {
		return nil
	}
	return s.out.Close(emit)
}
