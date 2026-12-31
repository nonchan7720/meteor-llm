package proxy_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

var azureDeployments = llm.NewDeployments([]llm.Deployment{
	{ModelName: "gpt-az", ID: "az-dep", Provider: llm.ProviderAzure, UpstreamModel: "responses/my-gpt-5", APIBase: "https://res.openai.azure.com"},
	{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
})

const azureResponse = `{"id":"resp_az","object":"response","model":"gpt-5-2025-08-07","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],` +
	`"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`

// The Responses API goes to Azure as it does to OpenAI, with the deployment's name for the model and
// without what Azure refuses.
func TestAzureResponses(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	e.gw.reply = reply(200, "application/json", azureResponse)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt-az","temperature":1,"input":[{"type":"message","role":"user","status":"completed","content":"hi"}],`+
		`"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Deployment.ID != "az-dep" || req.Path != "/responses" || body["model"] != "my-gpt-5" || body["temperature"] != 1.0 {
		t.Errorf("upstream %+v %v", req, body)
	}
	if item := body["input"].([]any)[0].(map[string]any); item["status"] != nil || item["content"] != "hi" {
		t.Errorf("input %v", body["input"])
	}
	if tool := body["tools"].([]any)[0].(map[string]any); tool["name"] != "f" || tool["function"] != nil {
		t.Errorf("tools %v", body["tools"])
	}
	resp := decode(t, w.Body.Bytes())
	if id := llm.EncodeResponseID("azure", "az-dep", "resp_az"); resp["id"] != id {
		t.Errorf("response id %v, want %s", resp["id"], id)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("successes %d", len(e.rec.successes))
	}
	if p := e.rec.successes[0].Payload; p.CustomLLMProvider != "azure" || p.Model != "azure/responses/my-gpt-5" || p.TotalTokens != 5 {
		t.Errorf("payload %+v", p)
	}
}

// A parameter the model does not take is refused, unless the call drops it: then neither the request nor
// its log has it. extra_body's fields are sent as they are.
func TestResponsesParams(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	e.gw.reply = reply(200, "application/json", azureResponse)
	const body = `"input":"hi","reasoning":{"effort":"low"},"max_output_tokens":5,"extra_body":{"max_output_tokens":4}}`
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt",`+body)
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != 400 || he.Class != "UnsupportedParamsError" {
		t.Fatalf("error %v", err)
	}
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","drop_params":true,`+body); err != nil {
		t.Fatal(err)
	}
	if _, sent := e.gw.last(t); sent["reasoning"] != nil || sent["max_output_tokens"] != 4.0 || sent["input"] != "hi" {
		t.Errorf("sent %v", sent)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 {
		t.Fatalf("successes %d", len(e.rec.successes))
	}
	if p := e.rec.successes[0].Payload.ModelParameters; len(p) != 1 || fmt.Sprint(p["max_output_tokens"]) != "16" {
		t.Errorf("logged parameters %v", p)
	}
}

// The Messages API reaches Azure through the Responses API, as it reaches OpenAI.
func TestAzureMessages(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	e.gw.reply = reply(200, "application/json", azureResponse)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt-az","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/responses" || body["model"] != "my-gpt-5" || body["max_output_tokens"] == nil {
		t.Errorf("upstream %+v %v", req, body)
	}
	if req.Header.Get("Anthropic-Beta") != "" {
		t.Errorf("anthropic headers forwarded to Azure: %v", req.Header)
	}
	if got := decode(t, w.Body.Bytes()); got["type"] != "message" || got["role"] != "assistant" {
		t.Errorf("response %v", got)
	}
}

func TestAzureRefusesContextManagement(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	_, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt-az","input":"hi","context_management":[{"type":"compaction","compact_threshold":1000}]}`)
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest || he.Class != "UnsupportedParamsError" {
		t.Errorf("error %v", err)
	}
	if len(e.gw.reqs) != 0 {
		t.Errorf("sent %+v", e.gw.reqs)
	}
	// sent all the same when the call drops unsupported parameters, as LiteLLM sends it
	e.gw.reply = reply(200, "application/json", azureResponse)
	if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt-az","input":"hi","drop_params":true,"context_management":[{"type":"compaction"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, body := e.gw.last(t); body["context_management"] == nil {
		t.Errorf("upstream body %v", body)
	}
}

// A response Azure made is read again from it.
func TestAzureResponsesOps(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	id := llm.EncodeResponseID("azure", "az-dep", "resp_az")
	e.gw.reply = reply(200, "application/json", `{"id":"resp_az","object":"response"}`)
	w := httptest.NewRecorder()
	err := e.svc.ResponsesOp(context.Background(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: "GET", ResponseID: id,
		Header: http.Header{"Openai-Beta": {"responses=v1"}}}, w)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := e.gw.last(t)
	if req.Deployment.ID != "az-dep" || req.Path != "/responses/resp_az" || req.Header.Get("Openai-Beta") != "responses=v1" {
		t.Errorf("upstream %+v", req)
	}
	if decode(t, w.Body.Bytes())["id"] != id {
		t.Errorf("response %s", w.Body.String())
	}
}

// Azure counts no tokens of a Messages request, as OpenAI does not.
func TestAzureCountTokens(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, azureDeployments)
	err := e.svc.CountTokens(context.Background(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"gpt-az","messages":[]}`)}, httptest.NewRecorder())
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest {
		t.Errorf("count_tokens: %v", err)
	}
}

// The Messages API reaches an Azure deployment through its Chat Completions, as LiteLLM sends it;
// messages_api: responses sends it to the Responses API instead.
func TestAzureMessagesAPISetting(t *testing.T) {
	t.Parallel()
	chat := `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4.1","choices":[{"index":0,"finish_reason":"stop",` +
		`"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	for _, c := range []struct {
		api, path, reply string
	}{
		{"", llm.AzureChatPath, chat},
		{string(llm.AzureMessagesChat), llm.AzureChatPath, chat},
		{string(llm.AzureMessagesResponses), "/responses", azureResponse},
	} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{{ModelName: "gpt-az", ID: "az", Provider: llm.ProviderAzure,
			UpstreamModel: "gpt-4.1", APIBase: "https://res.openai.azure.com", Azure: llm.Azure{MessagesAPI: llm.AzureMessagesAPI(c.api)}}}))
		e.gw.reply = reply(200, "application/json", c.reply)
		w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt-az","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
		if err != nil {
			t.Fatalf("messages_api %q: %v", c.api, err)
		}
		req, body := e.gw.last(t)
		if req.Path != c.path || body["model"] != "gpt-4.1" {
			t.Errorf("messages_api %q: sent %s %v", c.api, req.Path, body)
		}
		if got := decode(t, w.Body.Bytes()); got["type"] != "message" {
			t.Errorf("messages_api %q: response %v", c.api, got)
		}
	}
}

// An azure/ model of Mistral's or Cohere's goes through OpenAI's provider by the name azure/<model>, which the logs
// give it too: all but the answer of a Messages call. Its failures and prices are OpenAI's, but the Responses API's are
// Azure's: LiteLLM reads the provider from the name there. OpenAI has no price for the model, so LiteLLM tells none of
// a stream's cost, nor counts one.
func TestAzureModelThroughOpenAI(t *testing.T) {
	t.Parallel()
	const model = "azure/mistral-large-latest"
	response := strings.Replace(azureResponse, "gpt-5-2025-08-07", "m", 1)
	ds := llm.NewDeployments([]llm.Deployment{{
		ModelName: "mistral", ID: "m", Provider: llm.ProviderOpenAI, UpstreamModel: model, AzureModel: true,
		APIBase: "https://r.example/v1", APIKey: "k",
	}})
	for _, c := range []struct {
		ct                       hook.CallType
		body, path, answer       string
		litellmModel, errorsFrom string
		cost                     float64
	}{
		{hook.CallTypeResponses, `"input":"hi"`, "/responses", response, model, "azure", 7.2e-05},
		{hook.CallTypeCompletion, `"messages":[{"role":"user","content":"hi"}]`, "/chat/completions",
			`{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
			model, "openai", 0},
		{hook.CallTypeAnthropicMessages, `"max_tokens":20,"messages":[{"role":"user","content":"hi"}]`, "/responses", response, "openai/" + model, "openai", 0},
	} {
		t.Run(string(c.ct), func(t *testing.T) {
			t.Parallel()
			e := newEnvOf(t, ds)
			r, err := router.New(ds.All(), router.DefaultSettings(), noWait)
			if err != nil {
				t.Fatal(err)
			}
			e.svc = proxy.New(ds, e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithCostMap(cost.Default()))
			e.gw.reply = reply(200, "application/json", c.answer)
			w, err := e.create(t, c.ct, `{"model":"mistral",`+c.body+`}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Header().Get("X-Litellm-Response-Cost"); (got != "") != (c.cost > 0) {
				t.Errorf("cost header %q, want one of %v", got, c.cost)
			}
			if req, body := e.gw.last(t); req.Path != c.path || body["model"] != model {
				t.Errorf("upstream %s %v", req.Path, body)
			}
			e.gw.reply = reply(400, "application/json", `{"error":{"type":"invalid_request_error","message":"bad","param":null,"code":"c"}}`)
			_, err = e.create(t, c.ct, `{"model":"mistral",`+c.body+`}`)
			if se, ok := errors.AsType[*hook.ServiceError](err); !ok || se.Service != c.errorsFrom || se.StatusCode != 400 {
				t.Errorf("error %v, want one of %s", err, c.errorsFrom)
			}
			e.flush(t)
			if len(e.rec.successes) != 1 || len(e.rec.failures) != 1 {
				t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
			}
			ok, failed := e.rec.successes[0].Payload, e.rec.failures[0].Payload
			if ok.Model != model || ok.CustomLLMProvider != "openai" || string(ok.HiddenParams.LiteLLMModelName) != c.litellmModel {
				t.Errorf("success: %q %q %q", ok.Model, ok.CustomLLMProvider, ok.HiddenParams.LiteLLMModelName)
			}
			if math.Abs(ok.ResponseCost-c.cost) > 1e-12 {
				t.Errorf("cost %v, want %v", ok.ResponseCost, c.cost)
			}
			if ei := failed.ErrorInformation; ei.ErrorCode != "c" || ei.LLMProvider == nil || *ei.LLMProvider != c.errorsFrom {
				t.Errorf("error information %+v, want code c of %s", ei, c.errorsFrom)
			}
			if failed.Model != model || failed.CustomLLMProvider != "openai" || string(failed.HiddenParams.LiteLLMModelName) != model {
				t.Errorf("failure: %q %q %q", failed.Model, failed.CustomLLMProvider, failed.HiddenParams.LiteLLMModelName)
			}
		})
	}
}

// The start of a stream tells a cost of 0 of a model LiteLLM can price, as each registered one is, and nothing of one it
// cannot: an azure/ model called through OpenAI's provider whose row is Azure's.
func TestAzureModelStreamCostHeaders(t *testing.T) {
	t.Parallel()
	const chunk = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}` +
		"\n\ndata: [DONE]\n\n"
	deployment := func(model, base string, prices map[string]any) llm.Deployment {
		return llm.Deployment{ModelName: "m", ID: "m", Provider: llm.ProviderOpenAI, UpstreamModel: model, AzureModel: true, BaseModel: base, Prices: prices}
	}
	for name, c := range map[string]struct {
		d     llm.Deployment
		tells bool
	}{
		"row of Azure's":     {deployment("azure/mistral-large-latest", "", nil), false},
		"no row":             {deployment("azure/command-a-03-2025", "", nil), true},
		"base model":         {deployment("azure/mistral-large-latest", "azure/gpt-4o", nil), true},
		"unknown base model": {deployment("azure/mistral-large-latest", "azure/nope", nil), false},
		"own prices":         {deployment("azure/mistral-large-latest", "", map[string]any{"input_cost_per_token": 0.1}), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ds := llm.NewDeployments([]llm.Deployment{c.d})
			e := newEnvOf(t, ds)
			r, err := router.New(ds.All(), router.DefaultSettings(), noWait)
			if err != nil {
				t.Fatal(err)
			}
			e.svc = proxy.New(ds, e.gw, nil, e.cbs, proxy.WithRouter(r), proxy.WithCostMap(cost.Default()))
			e.gw.reply = reply(200, "text/event-stream", chunk)
			w, err := e.create(t, hook.CallTypeCompletion, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Header().Get("X-Litellm-Response-Cost-Original"); (got != "") != c.tells {
				t.Errorf("header %q, want one: %v", got, c.tells)
			}
		})
	}
}
