package proxy

import (
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesbridge"
)

// bridge serves a call on a deployment of the other API: the request is translated into that
// API's, and its response back into the client's, as LiteLLM does.
type bridge struct {
	// path is the upstream path of the other API.
	path string
	// request translates the client's body for the upstream model. chat are the parameters of the Chat
	// Completions call the translation goes through, which LiteLLM logs as the call's (see
	// chatparams.Logged): set as soon as they are known, so also with an error of a later step; nil if it
	// goes through none. Of a call that is one itself it is the reasoning alone, as the levels the
	// deployment declares have settled it, nil if it declares none.
	request func(body map[string]any, model string, opts translate.RequestOptions) (translated, chat map[string]any, err error)
	// response translates the upstream response for the client; req is the client's body, model the
	// model it names and upstream the deployment's.
	response func(resp, req map[string]any, model, upstream string) (map[string]any, error)
	// stream translates the upstream event stream for the client; req is the client's body, model the
	// model it names and upstream the deployment's.
	stream func(req map[string]any, model, upstream string) translate.Stream
	// chat, if set, is the chat messages LiteLLM sends a chat call of the client's body as: the
	// prompt its chat stream estimates the usage of a failed stream from (nil if it cannot translate
	// the body).
	chat func(body map[string]any, upstream string) []any
	// betas, if set, are the beta headers the translated request needs (anthropic-beta).
	betas func(body map[string]any) []string
	// upstreamError, if set, is the status, LiteLLM exception class and message of the upstream's
	// error response with status and body (LiteLLM's exception mapping of the provider); else they
	// are the upstream's.
	upstreamError func(status int, body string) (int, string, string)
	// reportedTotal, if set, is the total of tokens the upstream's response reports, which LiteLLM
	// logs and the client's response does not carry.
	reportedTotal func(resp map[string]any) int
	// chatUsage, if set, is the usage of the upstream's Chat Completions response, which LiteLLM logs in
	// place of the one the client's response is given; a stream of the bridge tells it as a chatUsager.
	chatUsage func(resp map[string]any) map[string]any
	// answeredModel, if set, is the model the upstream's response names, which the call is priced
	// by (the translated response names the client's model); a stream of the bridge tells it as an
	// answeredModeler.
	answeredModel func(resp map[string]any) string
	// logsAPIBase is whether the call's log names the deployment's api_base, as LiteLLM logs it,
	// rather than the URL the call was sent to.
	logsAPIBase bool
	// bind, if set, is the bridge for a deployment: the translation depends on the deployment's
	// settings, not only on its model.
	bind func(d llm.Deployment) *bridge
}

// answeredRequest are the options a request that was answered is translated again with, to read its
// response: dropping parameters changes only requests that are refused otherwise, so they translate
// every request that was sent as it was sent.
var answeredRequest = translate.RequestOptions{DropParams: true}

// levelsOf are the options that hold the reasoning effort levels d declares.
func levelsOf(d llm.Deployment, opts translate.RequestOptions) translate.RequestOptions {
	if levels := effortlevels.Of(d); levels != nil {
		opts.Levels = levels
	}
	return opts
}

// answeredBy is answeredRequest for a deployment whose settings the translation depends on.
func answeredBy(d llm.Deployment) translate.RequestOptions { return levelsOf(d, answeredRequest) }

// bridges are the translations by the client's call type and the deployment's provider.
var bridges = map[hook.CallType]map[llm.Provider]*bridge{
	// LiteLLM's LiteLLMMessagesToResponsesAPIHandler
	hook.CallTypeAnthropicMessages: {
		llm.ProviderOpenAI: {
			path: "/responses",
			request: func(body map[string]any, model string, opts translate.RequestOptions) (map[string]any, map[string]any, error) {
				translated, err := messagesbridge.ToResponsesRequest(body, model, opts)
				return translated, nil, hook.RefusedAt(hook.RefusedBeforeProvider, err)
			},
			response: func(resp, _ map[string]any, model, _ string) (map[string]any, error) {
				return messagesbridge.ToMessagesResponse(resp, model)
			},
			stream: func(req map[string]any, model, _ string) translate.Stream {
				return messagesbridge.NewMessagesStream(req, model)
			},
		},
		// LiteLLM's Messages to Chat Completions adapter, then its Bedrock Converse transformation
		llm.ProviderBedrockConverse: messagesConverse,
		// LiteLLM's Messages to Chat Completions adapter, then its Azure Chat Completions
		// transformation
		llm.ProviderAzureChat: messagesAzureChat,
	},
	// LiteLLM's Responses API bridge to Chat Completions, then its Anthropic chat transformation
	hook.CallTypeResponses: {
		llm.ProviderAnthropic: {path: "/v1/messages", bind: responsesAnthropicBridge},
		// LiteLLM's Responses API bridge to Chat Completions, then its Bedrock Converse transformation
		llm.ProviderBedrockConverse: responsesConverse,
	},
	// litellm.completion: each provider's chat transformation
	hook.CallTypeCompletion: {
		llm.ProviderOpenAIChat:      chatOpenAI,
		llm.ProviderAzureChat:       chatAzure,
		llm.ProviderBedrockConverse: chatConverse,
	},
}

func responsesAnthropicBridge(d llm.Deployment) *bridge {
	answered := answeredBy(d)
	return &bridge{
		path:    "/v1/messages",
		request: responsesbridge.ToAnthropicCall,
		betas:   responsesbridge.AnthropicBetas,
		response: func(resp, req map[string]any, model, _ string) (map[string]any, error) {
			out, err := responsesbridge.ToResponsesResponse(resp, req, model, answered)
			if err != nil {
				return nil, err
			}
			return responsesbridge.WithDeclaredTools(out), nil
		},
		stream: func(req map[string]any, model, upstream string) translate.Stream {
			return responsesbridge.NewResponsesStream(req, model, upstream, answered)
		},
	}
}

// bridgeFor is the translation a call type needs on a provider's deployment: nil when the
// deployment serves the call's API, ok false when nothing translates to it.
func bridgeFor(ct hook.CallType, p llm.Provider) (*bridge, bool) {
	if llm.ProviderOf(ct) == p {
		return nil, true
	}
	b, ok := bridges[ct][p]
	return b, ok
}
