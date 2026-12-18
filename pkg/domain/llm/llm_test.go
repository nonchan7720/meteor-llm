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

func TestDeployments(t *testing.T) {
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
	if llm.ProviderOf("aresponses") != llm.ProviderOpenAI || llm.ProviderOf("anthropic_messages") != llm.ProviderAnthropic || llm.ProviderOf("x") != "" {
		t.Error("ProviderOf")
	}
}

// TestDeploymentAPI: the API a deployment's requests are written in. LiteLLM sends a Bedrock model
// whose id names Claude to InvokeModel in the Messages API's format, and the others (and the
// converse/ route) to Converse, which this proxy does not speak yet.
func TestDeploymentAPI(t *testing.T) {
	for _, tt := range []struct {
		provider llm.Provider
		model    string
		api      llm.Provider
		serves   []hook.CallType
	}{
		{llm.ProviderOpenAI, "gpt-5", llm.ProviderOpenAI, []hook.CallType{hook.CallTypeResponses, hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens}},
		{llm.ProviderAnthropic, "claude-sonnet-4-5", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens, hook.CallTypeResponses}},
		{llm.ProviderBedrock, "anthropic.claude-3-haiku-20240307-v1:0", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages}},
		{llm.ProviderBedrock, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages}},
		{llm.ProviderBedrock, "invoke/anthropic.claude-3-haiku-20240307-v1:0", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages}},
		{llm.ProviderBedrock, "us-west-2/anthropic.claude-3-haiku-20240307-v1:0", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages}},
		{llm.ProviderBedrock, "converse/anthropic.claude-3-haiku-20240307-v1:0", "", nil},
		{llm.ProviderBedrock, "amazon.nova-pro-v1:0", "", nil},
		{llm.ProviderBedrock, "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc", "", nil},
		{llm.ProviderBedrock, "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-haiku-20240307-v1:0", llm.ProviderAnthropic, []hook.CallType{hook.CallTypeAnthropicMessages}},
		{llm.ProviderBedrock, "mantle/anthropic.claude-3-haiku-20240307-v1:0", "", nil},
		{llm.ProviderBedrock, "claude_platform/claude-sonnet-4-5", "", nil},
	} {
		d := llm.Deployment{Provider: tt.provider, UpstreamModel: tt.model}
		if got := d.API(); got != tt.api {
			t.Errorf("%s/%s: API() = %q, want %q", tt.provider, tt.model, got, tt.api)
		}
		for _, ct := range []hook.CallType{hook.CallTypeResponses, hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens} {
			if got, want := d.Serves(ct), slices.Contains(tt.serves, ct); got != want {
				t.Errorf("%s/%s: Serves(%s) = %v, want %v", tt.provider, tt.model, ct, got, want)
			}
		}
	}
}
