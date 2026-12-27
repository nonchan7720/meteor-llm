// Package llm is the model side of the proxy: the deployments requests go to, how a response id
// names its deployment, and the gateway port the infrastructure implements to reach a provider.
package llm

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Provider is the API a deployment speaks (LiteLLM's custom_llm_provider).
type Provider string

const (
	// ProviderOpenAI is an OpenAI-compatible API (the Responses API).
	ProviderOpenAI Provider = "openai"
	// ProviderAnthropic is the Anthropic Messages API.
	ProviderAnthropic Provider = "anthropic"
	// ProviderBedrock is Amazon Bedrock (LiteLLM's bedrock provider). Its calls are sent in the API
	// Deployment.API names: Anthropic's for InvokeModel of Claude, ProviderBedrockConverse's for
	// Converse.
	ProviderBedrock Provider = "bedrock"
	// ProviderBedrockConverse is Bedrock's Converse API: never a deployment's provider, the API a
	// Bedrock deployment's call is sent in.
	ProviderBedrockConverse Provider = "bedrock_converse"
	// ProviderAzure is Azure OpenAI (LiteLLM's azure provider): its calls are sent in the API
	// Deployment.API names (the OpenAI Responses API, or ProviderAzureChat's), at the URL and with
	// the credentials of an Azure resource (see Azure).
	ProviderAzure Provider = "azure"
	// ProviderAzureChat is Azure OpenAI's Chat Completions API: never a deployment's provider, the
	// API an Azure deployment's Chat Completions call is sent in, and its Messages API call, as
	// LiteLLM's /v1/messages adapter sends it (see Azure.MessagesAPI).
	ProviderAzureChat Provider = "azure_chat"
	// ProviderTypeSafe is TypeSafe.ai's System One API (Jev): it answers /v1/systemone calls only.
	ProviderTypeSafe Provider = "typesafe"
	// ProviderLocalJev answers /v1/systemone calls as LocalJev does: with the Chat Completions of a
	// model group of the proxy's, asked for a strict JSON schema (meteor-llm's own).
	ProviderLocalJev Provider = "localjev"
	// ProviderOpenAIChat is OpenAI's Chat Completions API: never a deployment's provider, the API an
	// OpenAI deployment's Chat Completions call is sent in, through LiteLLM's OpenAI chat
	// transformation.
	ProviderOpenAIChat Provider = "openai_chat"
	// ProviderAutoRouter is LiteLLM's auto router: a deployment of auto_router/complexity_router
	// routes each call to the model group of its tier (see ComplexityRouter), and is never sent one.
	ProviderAutoRouter Provider = "auto_router"
)

// OpenAIChatPath is the path of a call in OpenAI's Chat Completions API.
const OpenAIChatPath = "/chat/completions"

// AzureChatPath is the path of a call in Azure OpenAI's Chat Completions API: the gateway sends it
// to the deployment's chat/completions URL.
const AzureChatPath = "/chat/completions"

// BedrockConversePath is the path of a call in Bedrock's Converse API (its body a Converse request,
// "stream" naming ConverseStream): the gateway sends it to the deployment's model.
const BedrockConversePath = "/converse"

// ProviderOf is the provider whose API a call type is written for, or "" for none. A deployment of
// another provider is reached by translating the call (pkg/usecase/proxy's bridges). A Chat
// Completions call has none: LiteLLM transforms it for every provider, OpenAI's included.
func ProviderOf(callType hook.CallType) Provider {
	switch callType {
	case hook.CallTypeResponses, hook.CallTypeGetResponses, hook.CallTypeDeleteResponses,
		hook.CallTypeCancelResponses, hook.CallTypeListInputItems:
		return ProviderOpenAI
	case hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens:
		return ProviderAnthropic
	}
	return ""
}

// Deployment is one entry of model_list: where requests for ModelName go.
type Deployment struct {
	// ModelName is the name clients ask for (the model group).
	ModelName string
	// ID identifies the deployment (model_info.id, else the model name).
	ID            string
	Provider      Provider
	UpstreamModel string
	// APIBase is the provider's base URL; empty for the provider's default.
	APIBase string
	// ConfiguredAPIBase is the api_base of the deployment's litellm_params alone: LiteLLM's response
	// headers name it, and not one an environment variable gives.
	ConfiguredAPIBase string
	APIKey            string
	// Timeout bounds each read of the provider's answer (its headers, then each read of its body),
	// as LiteLLM's timeout does; none if 0.
	Timeout time.Duration
	// ChatTimeout replaces Timeout for a Chat Completions call when it is set: LiteLLM's router gives
	// one another default than the other APIs' calls.
	ChatTimeout time.Duration
	// StreamTimeout replaces Timeout for a stream when it is set (LiteLLM's stream_timeout).
	StreamTimeout time.Duration
	ExtraHeaders  map[string]string
	// DropParams is how calls to the deployment treat parameters its provider has no equivalent for.
	DropParams DropParams
	// AWS are the AWS settings of a Bedrock deployment.
	AWS AWS
	// Azure are the Azure settings of an Azure OpenAI deployment.
	Azure Azure
	// Routing is how the router weighs and treats the deployment within its group.
	Routing Routing
	// BaseModel is the model the deployment serves, when its name does not say (model_info's
	// base_model, else litellm_params'); empty for none.
	BaseModel string
	// Prices are the deployment's own prices (input_cost_per_token, ... of its litellm_params and
	// model_info), which price its calls instead of LiteLLM's cost map; nil for none.
	Prices map[string]any
	// AssistantPrefill is model_info.supports_assistant_prefill: whether the model takes a trailing
	// assistant turn as the start of its answer. Nil for unset (the model's capabilities say).
	AssistantPrefill *bool
	// ModelInfo are the deployment's model_info flags System One reads (get_model_info's): its
	// mode and whether it takes box questions, audio and video. Nil for unset.
	ModelInfo ModelInfo
	// LocalJev are the settings of a LocalJev deployment, whose UpstreamModel is the model group it
	// asks.
	LocalJev LocalJev
	// MaxInputTokens and MaxOutputTokens are model_info's max_input_tokens and max_output_tokens,
	// nil when unset (or not a whole number).
	MaxInputTokens, MaxOutputTokens *int
	// ComplexityRouter sets up the router of an auto_router/complexity_router deployment; nil for any
	// other deployment.
	ComplexityRouter *ComplexityRouter
}

// ComplexityRouter is an auto_router/complexity_router deployment's router, as the config sets it
// up (validated when it is loaded): its complexity_router_config, numbers as json.Number and the
// classifier's TypeSafe key and base resolved, and its complexity_router_default_model.
type ComplexityRouter struct {
	Config       map[string]any
	DefaultModel string
}

// LocalJev are how a LocalJev deployment asks its model group (LocalJev's settings): nil for
// LocalJev's defaults.
type LocalJev struct {
	// MalformedRetries is how many more times a group of questions is asked when the answer cannot
	// be read; MaxTokens bounds each answer (max_tokens).
	MalformedRetries, MaxTokens *int
	Temperature                 *float64
	// QuestionsPerCall and OutcomesPerCall bound the questions asked in one chat call, and their
	// outcomes (choices, levels; a noul question counts one).
	QuestionsPerCall, OutcomesPerCall *int
	// Seed sends each chat call a seed made from the request, as LocalJev does.
	Seed bool
	// ChatTemplateKwargs, when set, is sent as each chat call's chat_template_kwargs (JSON).
	ChatTemplateKwargs []byte
}

// ModelInfo are the model_info flags a System One call reads (supports_box_questions, ...), as
// LiteLLM reads them from the deployment's model_info: a flag that is not a boolean is unset.
type ModelInfo struct {
	Mode                                                         *string
	SupportsBoxQuestions, SupportsAudioInput, SupportsVideoInput *bool
}

// Routing are a deployment's router settings (LiteLLM's litellm_params and model_info).
type Routing struct {
	// Weight weighs the deployment in simple-shuffle.
	Weight float64
	// RPM and TPM are the deployment's requests and tokens per minute: simple-shuffle weighs by
	// them when no deployment has a weight, latency- and usage-based routing hold the deployment
	// to them. Nil for unset.
	RPM, TPM *float64
	// SharedRPM and SharedTPM are the limits another deployment of the same upstream model sets in its
	// model_info, which LiteLLM takes for those of a deployment that sets none when it counts its
	// usage and tells clients what is left of a group's limits. Nothing picks a deployment by them.
	SharedRPM, SharedTPM *float64
	// TokenLimits is whether the deployment sets itpm or otpm, which meteor-llm does not hold the
	// deployment to: LiteLLM counts the usage of a deployment with any of these limits.
	TokenLimits bool
	// Order is the deployment's priority tier: the lowest order present is picked first, the next
	// ones serve as fallbacks. Nil for none.
	Order *int
	// CooldownTime (model_info.cooldown_time) replaces the router's cooldown for this deployment,
	// and a request's; ParamsCooldownTime (litellm_params.cooldown_time) yields to a request's. 0
	// turns cooldowns of the deployment off; nil is unset.
	CooldownTime, ParamsCooldownTime *time.Duration
	// NumRetries replaces the router's num_retries for the calls this deployment fails. Nil for unset.
	NumRetries *int
	// AllowedFails is how many failures, within the cooldown window, the deployment takes before it
	// is cooled down (model_info.allowed_fails). Nil for the router's rule.
	AllowedFails *int
	// AllowedFailsPolicy is the allowed fails by failure class (model_info.allowed_fails_policy,
	// keyed by LiteLLM's field names: RateLimitErrorAllowedFails, ...).
	AllowedFailsPolicy map[string]int
	// MaxParallelRequests bounds the deployment's calls in flight in the process: its
	// max_parallel_requests, else its rpm, else its tpm as tpm/1000*6 (at least 1), as LiteLLM
	// derives it. 0 is no limit; nil is the router's default_max_parallel_requests.
	MaxParallelRequests *int
}

// Model is the deployment's model as model_list names it, with its provider (litellm_params.model).
func (d Deployment) Model() string { return string(d.Provider) + "/" + d.UpstreamModel }

// ReadTimeout is the timeout of a call to the deployment: of a stream when stream is set.
func (d Deployment) ReadTimeout(stream bool) time.Duration {
	if stream && d.StreamTimeout > 0 {
		return d.StreamTimeout
	}
	return d.Timeout
}

// AWS are LiteLLM's aws_* parameters of a deployment. Empty fields fall back to the SDK's default
// chain (environment, shared config, instance role, ...).
type AWS struct {
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	ProfileName     string
	// RoleName is the ARN of a role to assume.
	RoleName    string
	SessionName string
	ExternalID  string
	// RuntimeEndpoint replaces https://bedrock-runtime.<region>.amazonaws.com.
	RuntimeEndpoint string
}

// Azure are LiteLLM's Azure parameters of a deployment (litellm_params, else their environment
// variables, as the config resolves them). The deployment's APIKey is sent as the api-key header;
// without one, the call authenticates with a Microsoft Entra ID token, as LiteLLM's
// get_azure_ad_token takes it: from the client credentials (TenantID, ClientID, ClientSecret), else
// ADToken, else DefaultAzureCredential when TokenRefresh is set.
type Azure struct {
	// APIVersion is api_version: the api-version of the call, which LiteLLM resolves for each API
	// (see pkg/infrastructure/upstream's AzureURL); empty for LiteLLM's default.
	APIVersion string
	// EnvAPIVersion is AZURE_API_VERSION, which LiteLLM reads for a Chat Completions call when the
	// deployment has no api_version (and not for the Responses API).
	EnvAPIVersion string
	// ResponsesAPIVersion is responses_api_version: the api-version the Responses API is sent with,
	// whatever APIVersion says.
	ResponsesAPIVersion string
	// ADToken is azure_ad_token (AZURE_AD_TOKEN): a Microsoft Entra ID token sent as it is.
	ADToken string
	// TenantID, ClientID and ClientSecret are tenant_id, client_id and client_secret
	// (AZURE_TENANT_ID, AZURE_CLIENT_ID, AZURE_CLIENT_SECRET): a service principal whose tokens are
	// requested from Microsoft Entra ID.
	TenantID, ClientID, ClientSecret string
	// Scope is azure_scope (AZURE_SCOPE): the scope tokens are requested for.
	Scope string
	// TokenRefresh is litellm_settings.enable_azure_ad_token_refresh: a deployment with no other
	// credential gets its tokens from DefaultAzureCredential (environment, workload identity,
	// managed identity, Azure CLI, ...).
	TokenRefresh bool
	// MessagesAPI is messages_api: the API the deployment's Messages API calls are sent in,
	// AzureMessagesChat (LiteLLM's) when it is empty.
	MessagesAPI AzureMessagesAPI
}

// AzureMessagesAPI is an API an Azure deployment's Messages API calls are sent in.
type AzureMessagesAPI string

const (
	// AzureMessagesChat sends them to Azure's Chat Completions through LiteLLM's /v1/messages
	// adapter, as LiteLLM does (azure is none of its RESPONSES_API_PROVIDERS).
	AzureMessagesChat AzureMessagesAPI = "chat_completions"
	// AzureMessagesResponses sends them to Azure's Responses API, as LiteLLM sends them to OpenAI.
	AzureMessagesResponses AzureMessagesAPI = "responses"
)

// DefaultAzureScope is the scope Microsoft Entra ID tokens are requested for when the deployment
// names none, as LiteLLM's.
const DefaultAzureScope = "https://cognitiveservices.azure.com/.default"

// azureRoutes are LiteLLM's routing prefixes of an Azure model, not part of the deployment name
// (AzureOpenAIResponsesAPIConfig.get_stripped_model_name).
var azureRoutes = []string{"responses/", "o_series/", "azure_ai/", "gpt5_series/"}

// AzureDeploymentName is the deployment name an Azure model is sent as: the model without LiteLLM's
// routing prefixes.
func AzureDeploymentName(model string) string {
	for _, p := range azureRoutes {
		model = strings.ReplaceAll(model, p, "")
	}
	return model
}

// API is the API a call of the type is sent to the deployment in, "" for one this proxy cannot send
// it. A Bedrock deployment follows LiteLLM's routing: the Messages API of a model whose id names
// Claude goes through InvokeModel in the Messages API's own format (AmazonAnthropicClaudeMessagesConfig);
// the Messages API of other models and the Responses API go through litellm.completion, which
// sends them to Converse when the model's route is Converse. Bedrock's other APIs (InvokeModel for
// models other than Claude, its OpenAI Chat Completions and Responses, the Claude Platform,
// bedrock-mantle) are not served.
func (d Deployment) API(ct hook.CallType) Provider {
	if ct == hook.CallTypeSystemOne || d.Provider == ProviderTypeSafe || d.Provider == ProviderLocalJev {
		// System One is a Decisions provider's API alone (get_provider_decisions_config), which no
		// other API reaches
		if ct == hook.CallTypeSystemOne && (d.Provider == ProviderTypeSafe || d.Provider == ProviderLocalJev) {
			return d.Provider
		}
		return ""
	}
	if ct == hook.CallTypeCompletion {
		return d.chatAPI()
	}
	if d.Provider == ProviderAzure {
		// the Responses API is Azure's own; LiteLLM sends the Messages API to its Chat Completions,
		// unless the deployment asks for the Responses API, or its model is routed to it
		// ("responses/", which litellm.completion bridges to the Responses API)
		if ct == hook.CallTypeAnthropicMessages && d.Azure.MessagesAPI != AzureMessagesResponses &&
			!strings.HasPrefix(d.UpstreamModel, "responses/") {
			return ProviderAzureChat
		}
		return ProviderOpenAI
	}
	if d.Provider != ProviderBedrock {
		return d.Provider
	}
	model := d.UpstreamModel
	switch ct {
	case hook.CallTypeAnthropicMessages:
		switch {
		case bedrockMessagesInvoke(model):
			return ProviderAnthropic
		case bedrockMessagesOtherAPI(model):
			return ""
		}
	case hook.CallTypeResponses:
		if bedrockOpenAIResponses(model) {
			return ""
		}
	default:
		return ""
	}
	if bedrockRouteOf(model) == string(BedrockConverse) {
		return ProviderBedrockConverse
	}
	return ""
}

// TakesStreamOptions reports whether the deployment's model takes stream_options, as LiteLLM's
// get_supported_openai_params lists it: OpenAI's, Azure's and Bedrock Converse's do, Anthropic's
// and Bedrock InvokeModel's (Claude) do not.
func (d Deployment) TakesStreamOptions() bool {
	switch d.Provider {
	case ProviderAnthropic:
		return false
	case ProviderBedrock:
		return bedrockRouteOf(d.UpstreamModel) == string(BedrockConverse)
	}
	return true
}

// chatAPI is the API a Chat Completions call is sent to the deployment in: litellm.completion's
// own for each provider (OpenAI's and Azure's Chat Completions, Anthropic's Messages API), and for
// Bedrock the Converse API when the model's route is Converse (InvokeModel, Bedrock's OpenAI Chat
// Completions, the Claude Platform and bedrock-mantle are not served).
func (d Deployment) chatAPI() Provider {
	switch d.Provider {
	case ProviderOpenAI:
		return ProviderOpenAIChat
	case ProviderAzure:
		return ProviderAzureChat
	case ProviderBedrock:
		if bedrockRouteOf(d.UpstreamModel) == string(BedrockConverse) {
			return ProviderBedrockConverse
		}
		return ""
	}
	return d.Provider
}

// Serves reports whether the deployment takes a call of the type (whether a translation to its API
// exists is the proxy's to say). A Bedrock deployment takes the Messages, Responses and Chat
// Completions APIs (to create a message, a response or a chat completion) when API names one; a
// System One call is a TypeSafe deployment's, which takes no other.
func (d Deployment) Serves(ct hook.CallType) bool {
	if d.Provider == ProviderAutoRouter {
		// the router routes the call to another model group
		return false
	}
	if d.Provider == ProviderBedrock || d.Provider == ProviderTypeSafe || d.Provider == ProviderLocalJev || ct == hook.CallTypeSystemOne {
		return d.API(ct) != ""
	}
	return true
}

// StoresResponses reports whether the deployment keeps the responses it makes, for the calls on a
// stored response (GET, DELETE, cancel, input_items): a deployment of the Responses API itself.
func (d Deployment) StoresResponses() bool {
	return d.Provider == ProviderOpenAI || d.Provider == ProviderAzure
}

// Deployments are the configured deployments, in config order.
type Deployments struct {
	list []Deployment
}

// NewDeployments returns the deployments.
func NewDeployments(list []Deployment) *Deployments {
	return &Deployments{list: list}
}

// All are the deployments, in config order.
func (d *Deployments) All() []Deployment {
	return slices.Clone(d.list)
}

// Find is the first deployment of the model group.
func (d *Deployments) Find(modelName string) (Deployment, bool) {
	for _, dep := range d.list {
		if dep.ModelName == modelName {
			return dep, true
		}
	}
	return Deployment{}, false
}

// FindByID is the deployment with the id.
func (d *Deployments) FindByID(id string) (Deployment, bool) {
	for _, dep := range d.list {
		if dep.ID == id {
			return dep, true
		}
	}
	return Deployment{}, false
}

// OfProvider lists the deployments of a provider.
func (d *Deployments) OfProvider(p Provider) []Deployment {
	var out []Deployment
	for _, dep := range d.list {
		if dep.Provider == p {
			out = append(out, dep)
		}
	}
	return out
}

// Names lists the model groups, in config order.
func (d *Deployments) Names() []string {
	var out []string
	seen := map[string]bool{}
	for _, dep := range d.list {
		if !seen[dep.ModelName] {
			seen[dep.ModelName] = true
			out = append(out, dep.ModelName)
		}
	}
	return out
}

// DecodedResponseID is what a proxy response id carries.
type DecodedResponseID struct {
	Provider   string
	ModelID    string
	ResponseID string
}

const responseIDPrefix = "resp_"

// EncodeResponseID is the response id the client sees: the provider's id with the deployment that
// made it, so later calls on it (GET, DELETE, previous_response_id) reach the same deployment
// (LiteLLM's _build_responses_api_response_id).
func EncodeResponseID(provider, modelID, responseID string) string {
	raw := "litellm:custom_llm_provider:" + provider + ";model_id:" + modelID + ";response_id:" + responseID
	return responseIDPrefix + base64.StdEncoding.EncodeToString([]byte(raw))
}

// DecodeResponseID reads a response id made by EncodeResponseID.
func DecodeResponseID(id string) (DecodedResponseID, bool) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(id, responseIDPrefix))
	if err != nil {
		return DecodedResponseID{}, false
	}
	raw := string(b)
	// the id as EncodeResponseID writes it: split at the first model_id and the last response_id, so a
	// model id with the separators in it comes back whole
	if rest, ok := strings.CutPrefix(raw, "litellm:custom_llm_provider:"); ok {
		provider, rest, okModel := strings.Cut(rest, ";model_id:")
		modelID, responseID, okResponse := strings.CutLast(rest, ";response_id:")
		if okModel && okResponse {
			return DecodedResponseID{Provider: provider, ModelID: modelID, ResponseID: responseID}, true
		}
	}
	var out DecodedResponseID
	found := false
	for part := range strings.SplitSeq(raw, ";") {
		key, value, _ := strings.Cut(part, ":")
		switch key {
		case "litellm":
			// "litellm:custom_llm_provider:<provider>"
			if p, ok := strings.CutPrefix(value, "custom_llm_provider:"); ok {
				out.Provider = p
			}
		case "model_id":
			out.ModelID = value
		case "response_id":
			out.ResponseID = value
			found = true
		}
	}
	return out, found
}

// OriginalResponseID is the provider's id of a response id (the id itself if it is not encoded).
func OriginalResponseID(id string) string {
	if d, ok := DecodeResponseID(id); ok {
		return d.ResponseID
	}
	return id
}

// UpstreamRequest is a call to a deployment.
type UpstreamRequest struct {
	Deployment Deployment
	Method     string
	// Path is the API path under the provider's base, e.g. "/responses" or "/v1/messages".
	Path  string
	Query string
	// Header holds the client headers to forward (e.g. anthropic-version).
	Header http.Header
	Body   []byte
	// Stream is whether the call asks for a stream.
	Stream bool
	// DropParams leaves out what the provider has no equivalent for instead of refusing the call,
	// where the gateway translates the request itself.
	DropParams bool
}

// UpstreamResponse is the provider's answer; the caller closes Body.
type UpstreamResponse struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
	// URL is where the request was sent, without its query; empty when the gateway does not say.
	URL string
	// StreamFailed is an error response that stands for a stream the provider failed before its
	// first event (as LiteLLM answers one).
	StreamFailed bool
	// Class is the LiteLLM exception class of the failure a StreamFailed response stands for (the
	// BedrockError of an exception in Bedrock's event stream); empty, it goes by the status.
	Class string
	// Provider are the headers the provider sent, when Header is that of a body written in their place
	// (a relayed stream's); nil when Header has them.
	Provider http.Header
}

// ProviderHeader are the headers the provider sent.
func (r *UpstreamResponse) ProviderHeader() http.Header {
	if r.Provider != nil {
		return r.Provider
	}
	return r.Header
}

// Gateway sends requests to providers.
type Gateway interface {
	Send(ctx context.Context, req UpstreamRequest) (*UpstreamResponse, error)
}

// SendError is a call the provider did not answer, once the gateway knew where it goes.
type SendError struct {
	// URL is where the request was sent, as an UpstreamResponse has it.
	URL string
	Err error
}

func (e *SendError) Error() string { return e.Err.Error() }

func (e *SendError) Unwrap() error { return e.Err }

const maskedValue = "*****"

// secretQuery matches the names of query parameters that carry a credential.
var secretQuery = regexp.MustCompile(`(?i)key|token|secret|pass|pwd|signature|sig|credential|auth|code|jwt|session`)

// IsSecretQuery is whether the query parameter of this name, as it is written in a URL, may carry a
// credential.
func IsSecretQuery(name string) bool {
	if s, err := url.QueryUnescape(name); err == nil {
		name = s
	}
	return secretQuery.MatchString(name)
}

// WithoutUserinfo is a URL as it is written, less its user name and password.
func WithoutUserinfo(raw string) string {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		scheme, rest = "", raw
	} else {
		scheme += "://"
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 || !strings.Contains(rest[:end], "@") && !isHostPort(rest[:end]) {
		// the "/", "?" or "#" is one of a password that is not escaped
		end = len(rest)
	}
	if at := strings.LastIndexByte(rest[:end], '@'); at >= 0 {
		rest = rest[at+1:]
	}
	return scheme + rest
}

// isHostPort is whether what follows the host in s, if anything, is a port.
func isHostPort(s string) bool {
	_, port, _ := strings.Cut(s[strings.LastIndexByte(s, ']')+1:], ":")
	return strings.Trim(port, "0123456789") == ""
}

var (
	// queryParam is a parameter of a URL's query, pathParam one of its path (/v1;token=...).
	queryParam = regexp.MustCompile(`([?&;])([^=&;#]*)=([^&;#]+)`)
	pathParam  = regexp.MustCompile(`(;)([^=;/]*)=([^;/]+)`)
)

// SafeURL is a URL as a log may name it. LiteLLM masks what follows the first "key=" but its last
// four characters (mask_api_base_credentials); meteor-llm also leaves out the user name and password,
// and masks the other credentials of the URL and its fragment, which is never sent.
func SafeURL(raw string) string {
	raw, fragment, _ := strings.Cut(WithoutUserinfo(raw), "#")
	path, query, hasQuery := strings.Cut(raw, "?")
	raw = maskParams(pathParam, path)
	if hasQuery {
		raw += maskParams(queryParam, "?"+query)
	}
	if fragment != "" {
		fragment = "#" + maskedValue
	}
	i := strings.Index(raw, "key=")
	if i < 0 {
		return raw + fragment
	}
	i += len("key=")
	key := raw[i:]
	if len(key) < 2*4 {
		// four characters would be most of it
		return raw[:i] + maskedValue + fragment
	}
	return raw[:i] + maskedValue + key[len(key)-4:] + fragment
}

// maskParams is s with the credentials of its parameters masked but those SafeURL masks as LiteLLM does.
func maskParams(param *regexp.Regexp, s string) string {
	return param.ReplaceAllStringFunc(s, func(p string) string {
		m := param.FindStringSubmatch(p)
		if strings.HasSuffix(m[2], "key") || !IsSecretQuery(m[2]) {
			return p
		}
		return m[1] + m[2] + "=" + maskedValue
	})
}

// errInvalidURL stands for what net/url says of a URL it cannot read, which quotes parts of it: also of
// a password.
var errInvalidURL = errors.New("the URL is not valid")

// SafeURLError is err with the URL a *url.Error in it names, and each of bases it quotes, as SafeURL has
// them.
func SafeURLError(err error, bases ...string) error {
	safe := err.Error()
	if ue, ok := errors.AsType[*url.Error](err); ok {
		before := ue.Error()
		ue.URL = SafeURL(ue.URL)
		if ue.Op == "parse" {
			ue.Err = errInvalidURL
		}
		// also in the text of an error around it, which was written before
		safe = strings.ReplaceAll(safe, before, ue.Error())
	}
	for _, base := range bases {
		if base = strings.TrimRight(base, "/"); base != "" {
			safe = strings.ReplaceAll(safe, base, SafeURL(base))
		}
	}
	if safe == err.Error() {
		return err
	}
	return &safeError{text: safe, err: err}
}

type safeError struct {
	text string
	err  error
}

func (e *safeError) Error() string { return e.text }

func (e *safeError) Unwrap() error { return e.err }
