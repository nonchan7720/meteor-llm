package llm_test

import (
	"encoding/base64"
	"slices"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func TestResponseID(t *testing.T) {
	t.Parallel()
	id := llm.EncodeResponseID("openai", "dep-1", "resp_abc")
	raw := "litellm:custom_llm_provider:openai;model_id:dep-1;response_id:resp_abc"
	if id != "resp_"+base64.StdEncoding.EncodeToString([]byte(raw)) {
		t.Errorf("encoded %q", id)
	}
	got, ok := llm.DecodeResponseID(id)
	if !ok || got.Provider != "openai" || got.ModelID != "dep-1" || got.ResponseID != "resp_abc" {
		t.Errorf("decoded %+v %v", got, ok)
	}
	if _, ok := llm.DecodeResponseID("resp_abc"); ok {
		t.Error("a provider id decoded")
	}
	if got := llm.OriginalResponseID("resp_abc"); got != "resp_abc" {
		t.Errorf("original of a provider id: %q", got)
	}
	if got := llm.OriginalResponseID(id); got != "resp_abc" {
		t.Errorf("original: %q", got)
	}
}

// TestResponseIDModelIDWithSeparators: a model_info.id holding the separators of the encoded id
// still comes back whole.
func TestResponseIDModelIDWithSeparators(t *testing.T) {
	t.Parallel()
	for _, modelID := range []string{"team;a", "x;response_id:y", "a:b;model_id:c"} {
		got, ok := llm.DecodeResponseID(llm.EncodeResponseID("anthropic", modelID, "msg_1"))
		if !ok || got.Provider != "anthropic" || got.ModelID != modelID || got.ResponseID != "msg_1" {
			t.Errorf("%q: decoded %+v %v", modelID, got, ok)
		}
	}
}

func TestDeployments(t *testing.T) {
	t.Parallel()
	ds := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "a", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "gpt", ID: "b", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o-mini"},
		{ModelName: "claude", ID: "c", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x", Timeout: time.Second},
	})
	if d, ok := ds.Find("gpt"); !ok || d.ID != "a" {
		t.Errorf("find gpt: %+v", d)
	}
	if d, ok := ds.FindByID("b"); !ok || d.UpstreamModel != "gpt-4o-mini" {
		t.Errorf("find by id: %+v", d)
	}
	if _, ok := ds.Find("nope"); ok {
		t.Error("unknown found")
	}
	if got := ds.Names(); len(got) != 2 || got[0] != "gpt" || got[1] != "claude" {
		t.Errorf("names %v", got)
	}
	if got := ds.OfProvider(llm.ProviderOpenAI); len(got) != 2 {
		t.Errorf("openai deployments %v", got)
	}
}

func TestProviderFor(t *testing.T) {
	t.Parallel()
	if llm.ProviderOf("aresponses") != llm.ProviderOpenAI || llm.ProviderOf("anthropic_messages") != llm.ProviderAnthropic || llm.ProviderOf("x") != "" {
		t.Error("ProviderOf")
	}
}

// TestDeploymentAPI: the API a deployment's requests are written in. LiteLLM sends a Bedrock model
// whose id names Claude to InvokeModel in the Messages API's format, and the others (and the
// converse/ route) to Converse, which this proxy does not speak yet.
func TestDeploymentAPI(t *testing.T) {
	t.Parallel()
	const (
		ant      = llm.ProviderAnthropic
		converse = llm.ProviderBedrockConverse
	)
	msgs, resp, count := hook.CallTypeAnthropicMessages, hook.CallTypeResponses, hook.CallTypeAnthropicCountTokens
	for _, tt := range []struct {
		provider llm.Provider
		model    string
		// api is the API of the Messages and the Responses API, in that order
		api [2]llm.Provider
	}{
		{llm.ProviderOpenAI, "gpt-5", [2]llm.Provider{llm.ProviderOpenAI, llm.ProviderOpenAI}},
		{llm.ProviderAnthropic, "claude-sonnet-4-5", [2]llm.Provider{ant, ant}},
		// Azure: the Messages API through LiteLLM's adapter to Chat Completions, the Responses API as it is
		{llm.ProviderAzure, "my-gpt-5", [2]llm.Provider{llm.ProviderAzureChat, llm.ProviderOpenAI}},
		// Claude: the Messages API through InvokeModel, the Responses API through Converse
		{llm.ProviderBedrock, "anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{ant, converse}},
		{llm.ProviderBedrock, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", [2]llm.Provider{ant, converse}},
		{llm.ProviderBedrock, "us-west-2/anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{ant, converse}},
		{llm.ProviderBedrock, "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{ant, converse}},
		// invoke/ sends the Responses API to InvokeModel's chat format, which is not served
		{llm.ProviderBedrock, "invoke/anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{ant, ""}},
		{llm.ProviderBedrock, "converse/anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{converse, converse}},
		{llm.ProviderBedrock, "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc", [2]llm.Provider{converse, converse}},
		{llm.ProviderBedrock, "amazon.nova-pro-v1:0", [2]llm.Provider{converse, converse}},
		{llm.ProviderBedrock, "meta.llama3-1-8b-instruct-v1:0", [2]llm.Provider{converse, converse}},
		// models LiteLLM sends to InvokeModel, bedrock-runtime's OpenAI surfaces or other APIs
		{llm.ProviderBedrock, "amazon.titan-text-express-v1", [2]llm.Provider{"", ""}},
		{llm.ProviderBedrock, "cohere.command-r-plus-v1:0", [2]llm.Provider{"", ""}},
		{llm.ProviderBedrock, "us.openai.gpt-5.6-luna", [2]llm.Provider{"", ""}},
		{llm.ProviderBedrock, "gpt-luna-latest", [2]llm.Provider{converse, ""}},
		{llm.ProviderBedrock, "mantle/anthropic.claude-3-haiku-20240307-v1:0", [2]llm.Provider{"", ""}},
		{llm.ProviderBedrock, "claude_platform/claude-sonnet-4-5", [2]llm.Provider{"", ""}},
	} {
		d := llm.Deployment{Provider: tt.provider, UpstreamModel: tt.model}
		for i, ct := range []hook.CallType{msgs, resp} {
			if got := d.API(ct); got != tt.api[i] {
				t.Errorf("%s/%s: API(%s) = %q, want %q", tt.provider, tt.model, ct, got, tt.api[i])
			}
			if got, want := d.Serves(ct), tt.api[i] != ""; got != want {
				t.Errorf("%s/%s: Serves(%s) = %v, want %v", tt.provider, tt.model, ct, got, want)
			}
		}
		// count_tokens is not sent to Bedrock
		if got, want := d.Serves(count), tt.provider != llm.ProviderBedrock; got != want {
			t.Errorf("%s/%s: Serves(count_tokens) = %v, want %v", tt.provider, tt.model, got, want)
		}
	}
}

// LiteLLM answers 404 for a model it sends to InvokeModel and whose provider it cannot tell.
func TestUnknownInvokeProvider(t *testing.T) {
	t.Parallel()
	const profile = "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/"
	msgs, resp, chat, count := hook.CallTypeAnthropicMessages, hook.CallTypeResponses, hook.CallTypeCompletion, hook.CallTypeAnthropicCountTokens
	for model, want := range map[string][]hook.CallType{
		profile + "abc123":                      nil, // Converse
		"invoke/" + profile + "abc123":          {msgs, resp, chat},
		"invoke/" + profile + "myclaude":        {resp, chat}, // the Messages API in Claude's format
		"invoke/foo":                            {msgs, resp, chat},
		"us-west-2/x/foo":                       {msgs, resp, chat},
		"invoke/meta.llama3-1-8b-instruct-v1:0": nil,
		"mantle/foo":                            nil,
	} {
		d := llm.Deployment{Provider: llm.ProviderBedrock, UpstreamModel: model}
		for _, ct := range []hook.CallType{msgs, resp, chat, count} {
			if got := d.UnknownInvokeProvider(ct); got != slices.Contains(want, ct) {
				t.Errorf("%s: UnknownInvokeProvider(%s) = %v", model, ct, got)
			}
		}
	}
	if (llm.Deployment{Provider: llm.ProviderOpenAI, UpstreamModel: "invoke/foo"}).UnknownInvokeProvider(chat) {
		t.Error("an OpenAI deployment")
	}
}

// A System One call is a TypeSafe deployment's alone, which takes no other call.
func TestSystemOneAPI(t *testing.T) {
	t.Parallel()
	calls := []hook.CallType{hook.CallTypeResponses, hook.CallTypeAnthropicMessages, hook.CallTypeCompletion, hook.CallTypeAnthropicCountTokens}
	ts := llm.Deployment{Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest"}
	if got := ts.API(hook.CallTypeSystemOne); got != llm.ProviderTypeSafe || !ts.Serves(hook.CallTypeSystemOne) {
		t.Errorf("typesafe: API(asystemone) = %q, Serves %v", got, ts.Serves(hook.CallTypeSystemOne))
	}
	for _, ct := range calls {
		if ts.Serves(ct) || ts.API(ct) != "" {
			t.Errorf("typesafe serves %s", ct)
		}
	}
	for _, p := range []llm.Provider{llm.ProviderOpenAI, llm.ProviderAnthropic, llm.ProviderAzure, llm.ProviderBedrock} {
		d := llm.Deployment{Provider: p, UpstreamModel: "amazon.nova-pro-v1:0"}
		if d.Serves(hook.CallTypeSystemOne) || d.API(hook.CallTypeSystemOne) != "" {
			t.Errorf("%s serves asystemone", p)
		}
	}
}

func TestAzureDeployment(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]string{
		"my-gpt":                "my-gpt",
		"responses/my-gpt":      "my-gpt",
		"o_series/my-o3":        "my-o3",
		"gpt5_series/my-gpt-5":  "my-gpt-5",
		"azure_ai/gpt-4o":       "gpt-4o",
		"team/responses/my-gpt": "team/my-gpt",
	} {
		if got := llm.AzureDeploymentName(model); got != want {
			t.Errorf("AzureDeploymentName(%q) = %q, want %q", model, got, want)
		}
	}
	for p, stores := range map[llm.Provider]bool{llm.ProviderOpenAI: true, llm.ProviderAzure: true, llm.ProviderAnthropic: false, llm.ProviderBedrock: false} {
		if got := (llm.Deployment{Provider: p}).StoresResponses(); got != stores {
			t.Errorf("%s: StoresResponses() = %v, want %v", p, got, stores)
		}
	}
}

// TestAzureMessagesAPI: messages_api responses sends an Azure deployment's Messages API calls to its Responses API.
func TestAzureMessagesAPI(t *testing.T) {
	t.Parallel()
	for api, want := range map[llm.AzureMessagesAPI]llm.Provider{
		"":                         llm.ProviderAzureChat,
		llm.AzureMessagesChat:      llm.ProviderAzureChat,
		llm.AzureMessagesResponses: llm.ProviderOpenAI,
	} {
		d := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: "gpt-4.1", Azure: llm.Azure{MessagesAPI: api}}
		if got := d.API(hook.CallTypeAnthropicMessages); got != want {
			t.Errorf("messages_api %q: API(messages) = %q, want %q", api, got, want)
		}
		if got := d.API(hook.CallTypeResponses); got != llm.ProviderOpenAI {
			t.Errorf("messages_api %q: API(responses) = %q, want openai", api, got)
		}
	}
}
