package llm_test

import (
	"encoding/base64"
	"testing"
	"time"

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
