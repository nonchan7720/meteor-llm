package proxy_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// chatParamsDeployments are the deployments of the golden cases, as testdata/gen/chat_params.py has them.
func chatParamsDeployments() *llm.Deployments {
	azure := llm.Azure{APIVersion: "2025-04-01-preview"}
	var ds []llm.Deployment
	for _, d := range []llm.Deployment{
		{ModelName: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "gpt-o3", Provider: llm.ProviderOpenAI, UpstreamModel: "o3-mini"},
		{ModelName: "gpt-5", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-5.1"},
		{ModelName: "azure", Provider: llm.ProviderAzure, UpstreamModel: "gpt-4o", Azure: azure},
		{ModelName: "azure-o3", Provider: llm.ProviderAzure, UpstreamModel: "o3", Azure: azure},
		{ModelName: "azure-5", Provider: llm.ProviderAzure, UpstreamModel: "gpt-5.1", Azure: azure},
		{ModelName: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5"},
		{ModelName: "opus", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-opus-4-7"},
		{ModelName: "claude-bedrock", Provider: llm.ProviderBedrock, UpstreamModel: "converse/anthropic.claude-sonnet-4-5-20250929-v1:0"},
		{ModelName: "opus-bedrock", Provider: llm.ProviderBedrock, UpstreamModel: "converse/anthropic.claude-opus-4-7"},
		{ModelName: "nova", Provider: llm.ProviderBedrock, UpstreamModel: "converse/amazon.nova-pro-v1:0"},
		{ModelName: "nova-2", Provider: llm.ProviderBedrock, UpstreamModel: "converse/amazon.nova-2-lite-v1:0"},
		{ModelName: "gpt-oss", Provider: llm.ProviderBedrock, UpstreamModel: "converse/openai.gpt-oss-120b-1:0"},
	} {
		d.ID, d.APIBase = d.ModelName, "https://provider.example"
		ds = append(ds, d)
		name := d.ModelName
		d.ModelName += "-allowed"
		d.ID, d.AllowedOpenAIParams = d.ModelName, []any{"seed", "top_p"}
		ds = append(ds, d)
		d.ModelName, d.AllowedOpenAIParams = name+"-levels", nil
		d.ID, d.Info = d.ModelName, map[string]any{"reasoning_effort_levels": []any{"low", "high"}}
		ds = append(ds, d)
	}
	return llm.NewDeployments(ds)
}

// effortDeployment is the deployment of a golden case of the Messages API's efforts (effort_deployments).
func effortDeployment(t *testing.T, name string) *llm.Deployments {
	d := llm.Deployment{ID: name, ModelName: name, Provider: llm.ProviderOpenAI, APIBase: "https://provider.example"}
	i, ok := strings.CutPrefix(name, "effort-info-")
	if !ok {
		d.UpstreamModel = strings.TrimPrefix(name, "effort-")
		return llm.NewDeployments([]llm.Deployment{d})
	}
	n, err := strconv.Atoi(i)
	if err != nil {
		t.Fatal(err)
	}
	info := []struct {
		model string
		info  map[string]any
	}{
		{"mine", map[string]any{"base_model": "gpt-5"}},
		{"mine", map[string]any{"base_model": "openai/gpt-6-sol"}},
		{"mine", map[string]any{"supports_reasoning": true}},
		{"mine", map[string]any{"supports_reasoning": false}},
		{"mine", map[string]any{"supports_minimal_reasoning_effort": true}},
		{"mine", map[string]any{"mode": "chat"}},
		{"gpt-5", map[string]any{"supports_reasoning": false}},
		{"gpt-5", map[string]any{"supports_none_reasoning_effort": true}},
		{"gpt-5.1", map[string]any{"default_reasoning_effort": "low"}},
		{"gpt-5", map[string]any{"base_model": "gpt-4o"}},
		{"gpt-5", map[string]any{"base_model": "gpt-5.1"}},
		{"gpt-4o", map[string]any{"reasoning_effort_levels": []any{"low", "high"}}},
		{"gpt-5", map[string]any{"reasoning_effort_levels": []any{}}},
		{"gpt-5", map[string]any{"reasoning_effort_levels": []any{"none"}}},
		{"mine", map[string]any{"reasoning_effort_levels": []any{"none", "max"}}},
		{"gpt-5.6", map[string]any{"reasoning_effort_levels": []any{"minimal", "low"}, "reasoning_effort_rounding": "down"}},
	}[n]
	d.UpstreamModel, d.Info = info.model, info.info
	d.BaseModel, _ = info.info["base_model"].(string)
	return llm.NewDeployments([]llm.Deployment{d})
}

// A call that allows parameters its model does not take, and one to a deployment that declares the reasoning
// efforts it takes, send and log what LiteLLM does: testdata/chat_params.json.
func TestChatParams(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/chat_params.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		API             string         `json:"api"`
		Model           string         `json:"model"`
		Name            string         `json:"name"`
		Request         map[string]any `json:"request"`
		Sent            map[string]any `json:"sent"`
		ModelParameters map[string]any `json:"model_parameters"`
		Error           *struct {
			Class  string `json:"class"`
			Status int    `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	callTypes := map[string]hook.CallType{
		"chat": hook.CallTypeCompletion, "responses": hook.CallTypeResponses, "messages": hook.CallTypeAnthropicMessages,
	}
	for _, c := range cases {
		t.Run(c.API+"/"+c.Model+"/"+c.Name, func(t *testing.T) {
			t.Parallel()
			ds := chatParamsDeployments()
			if strings.HasPrefix(c.Model, "effort-") {
				ds = effortDeployment(t, c.Model)
			}
			e := newEnvOf(t, ds)
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				if req.Path == llm.OpenAIChatPath {
					req.Path = llm.AzureChatPath // it answers alike
				}
				return translatedReply(ctx, req)
			}
			request := maps.Clone(c.Request)
			request["model"], request["num_retries"] = c.Model, 0
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.create(t, callTypes[c.API], string(body))
			e.flush(t)
			logs := slices.Concat(e.rec.successes, e.rec.failures)
			if len(logs) != 1 {
				t.Fatalf("%d logs", len(logs))
			}
			p := logs[0].Payload
			if c.Error != nil {
				if err == nil {
					t.Fatalf("no error, want %v", *c.Error)
				}
				if info := p.ErrorInformation; info.ErrorClass != c.Error.Class || info.ErrorCode != strconv.Itoa(c.Error.Status) {
					t.Errorf("error %v (%v), want %v", info, err, *c.Error)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if c.Sent["stream"] == false {
					delete(c.Sent, "stream") // what a provider takes a call without it for
				}
				_, sent := e.gw.last(t)
				if !reflect.DeepEqual(sent, c.Sent) {
					t.Errorf("sent %v, want %v", sent, c.Sent)
				}
			}
			if got := asJSON(t, p.ModelParameters); !reflect.DeepEqual(got, any(c.ModelParameters)) {
				t.Errorf("model_parameters %v, want %v", got, c.ModelParameters)
			}
		})
	}
}

// The log of a chat call with rounded parameters has its messages as a during_call guardrail masked them.
func TestLogsRoundedChatCallsMasked(t *testing.T) {
	t.Parallel()
	g := &guard{base: guardrail.Base{Name: "mask", Mode: guardrail.Mode{guardrail.DuringCall}, DefaultOn: true}, apply: upper}
	e := newEnvOf(t, chatParamsDeployments(), g)
	e.gw.reply = translatedReply
	if _, err := e.create(t, hook.CallTypeCompletion, `{"model":"azure-5-levels","reasoning_effort":"medium","system":"secret",`+
		`"messages":[{"role":"user","content":"secret"}]}`); err != nil {
		t.Fatal(err)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("%d successes", len(e.rec.successes))
	}
	p := e.rec.successes[0].Payload
	if got, _ := json.Marshal(p.Messages); string(got) != `[{"content":"SECRET","role":"user"}]` {
		t.Errorf("messages %s", got)
	}
	if all, _ := json.Marshal(p); strings.Contains(string(all), "secret") {
		t.Errorf("logged %s", all)
	}
	if p.ModelParameters["reasoning_effort"] != "high" {
		t.Errorf("model_parameters %v", p.ModelParameters)
	}
}
