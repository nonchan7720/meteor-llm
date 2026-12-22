package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// translatedDeployments are the deployments of the golden cases, as testdata/gen/translated_log.py has them.
var translatedDeployments = llm.NewDeployments([]llm.Deployment{
	{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5-20250929", APIBase: "https://provider.example"},
	{ModelName: "claude-bedrock", ID: "claude-bedrock", Provider: llm.ProviderBedrock, UpstreamModel: "us.anthropic.claude-sonnet-4-5-20250929-v1:0", APIBase: "https://provider.example"},
	{ModelName: "nova", ID: "nova", Provider: llm.ProviderBedrock, UpstreamModel: "amazon.nova-lite-v1:0", APIBase: "https://provider.example"},
	{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-upstream", APIBase: "https://provider.example"},
	{ModelName: "gpt-reasoning", ID: "gpt-reasoning", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-5.1", APIBase: "https://provider.example"},
	{ModelName: "azure", ID: "azure", Provider: llm.ProviderAzure, UpstreamModel: "gpt-4o", APIBase: "https://provider.example", Azure: llm.Azure{APIVersion: "2025-04-01-preview"}},
	{ModelName: "azure-responses", ID: "azure-responses", Provider: llm.ProviderAzure, UpstreamModel: "responses/gpt-4o", APIBase: "https://provider.example", Azure: llm.Azure{APIVersion: "2025-04-01-preview"}},
})

// A call translated into another API is logged with the messages the client sent and the parameters of the
// request LiteLLM translated, and a refused one with what LiteLLM knew of the call when it refused it:
// testdata/translated_log.json is what LiteLLM logs.
func TestTranslatedCallsLog(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/translated_log.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		API             string         `json:"api"`
		Model           string         `json:"model"`
		Name            string         `json:"name"`
		Request         map[string]any `json:"request"`
		Error           map[string]any `json:"error"`
		Messages        any            `json:"messages"`
		ModelParameters map[string]any `json:"model_parameters"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.API+"/"+c.Model+"/"+c.Name, func(t *testing.T) {
			t.Parallel()
			e := newEnvOf(t, translatedDeployments)
			e.gw.reply = translatedReply
			callType := hook.CallTypeResponses
			if c.API == "messages" {
				callType = hook.CallTypeAnthropicMessages
			}
			c.Request["model"], c.Request["num_retries"] = c.Model, 0
			body, err := json.Marshal(c.Request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.create(t, callType, string(body))
			if (err != nil) != (c.Error != nil) {
				t.Fatalf("error %v", err)
			}
			e.flush(t)
			logs := append(e.rec.successes, e.rec.failures...)
			if len(logs) == 0 {
				t.Fatal("not logged")
			}
			p := logs[0].Payload
			if got := asJSON(t, p.Messages); !reflect.DeepEqual(got, c.Messages) {
				t.Errorf("messages %v, want %v", got, c.Messages)
			}
			if got := asJSON(t, p.ModelParameters); !reflect.DeepEqual(got, any(c.ModelParameters)) {
				t.Errorf("model_parameters %v, want %v", got, c.ModelParameters)
			}
			if c.Error == nil {
				return
			}
			got := asJSON(t, map[string]any{
				"error_class": p.ErrorInformation.ErrorClass, "llm_provider": p.ErrorInformation.LLMProvider,
				"custom_llm_provider": p.CustomLLMProvider, "api_base": p.APIBase != "",
			})
			if !reflect.DeepEqual(got, any(c.Error)) {
				t.Errorf("error %v, want %v (%v)", got, c.Error, err)
			}
		})
	}
}

// The tools of a translated response are those the OpenAI SDK reads in the request's: with null for what they
// leave out, or as they were sent when one is no tool the SDK knows. LiteLLM's answers, with the SDK of its image.
func TestTranslatedResponseTools(t *testing.T) {
	t.Parallel()
	const function = `{"type":"function","name":"f","parameters":{}}`
	const declared = `{"type":"function","name":"f","parameters":{},"description":null,"strict":null,"defer_loading":null}`
	for name, c := range map[string]struct{ tools, want string }{
		"function":     {`[` + function + `]`, `[` + declared + `]`},
		"extra fields": {`[{"type":"function","name":"f","parameters":{},"x":1}]`, `[{"type":"function","name":"f","parameters":{},"description":null,"strict":null,"defer_loading":null,"x":1}]`},
		"custom":       {`[{"type":"custom","name":"c"}]`, `[{"type":"custom","name":"c","description":null,"format":null,"defer_loading":null}]`},
		"namespace": {
			`[{"type":"namespace","name":"n","description":"d","tools":[` + function + `]}]`,
			`[{"type":"namespace","name":"n","description":"d","tools":[` + declared + `]}]`,
		},
		"not declared": {`[` + function + `,{"type":"function","name":"g","parameters":{},"strict":1}]`, `[` + function + `,{"type":"function","name":"g","parameters":{},"strict":1}]`},
	} {
		for _, model := range []string{"claude", "claude-bedrock", "nova"} {
			t.Run(name+"/"+model, func(t *testing.T) {
				t.Parallel()
				e := newEnvOf(t, translatedDeployments)
				e.gw.reply = translatedReply
				res, err := e.create(t, hook.CallTypeResponses, `{"model":"`+model+`","input":"hi","tools":`+c.tools+`}`)
				if err != nil {
					t.Fatal(err)
				}
				var got struct{ Tools any }
				var want any
				if err := errors.Join(json.Unmarshal(res.Body.Bytes(), &got), json.Unmarshal([]byte(c.want), &want)); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got.Tools, want) {
					t.Errorf("tools %v, want %v", got.Tools, want)
				}
			})
		}
	}
}

// No credential of a request reaches its log, whatever a bridge makes of the field that carries it: not
// where LiteLLM would log it either.
func TestTranslatedCallsLogNoCredential(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-value"
	fields := map[hook.CallType]map[string]string{
		hook.CallTypeResponses: {
			"mcp":          `"tools":[{"type":"mcp","server_label":"m","server_url":"https://u:SECRET@mcp.example/sse?api_key=SECRET","authorization":"SECRET","headers":{"X-Key":"SECRET","Cookie":"SECRET"}}]`,
			"nested":       `"tools":[{"type":"namespace","name":"n","description":"d","tools":[{"type":"mcp","server_label":"m","server_url":"https://mcp.example","authorization":"SECRET"}]}]`,
			"container":    `"tools":[{"type":"code_interpreter","container":{"type":"auto","network_policy":{"type":"allowlist","allowed_domains":["a.example"],"domain_secrets":[{"domain":"a.example","name":"K","value":"SECRET"}]}}}]`,
			"function":     `"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}},"headers":{"a":"SECRET"},"password":"SECRET"}]`,
			"tool search":  `"input":[{"role":"user","content":"hi"},{"type":"tool_search_output","call_id":"c","status":"completed","tools":[{"type":"mcp","server_label":"m","server_url":"https://mcp.example","authorization":"SECRET"}]}]`,
			"own fields":   `"extra_headers":{"Authorization":"SECRET"},"extra_body":{"tools":[{"type":"mcp","authorization":"SECRET"}],"api_key":"SECRET"},"aws_secret_access_key":"SECRET","authorization":"SECRET"`,
			"mcp servers":  `"mcp_servers":[{"type":"url","name":"m","url":"https://mcp.example","authorization_token":"SECRET"}]`,
			"tool choice":  `"tools":[{"type":"mcp","server_label":"m","server_url":"https://mcp.example","headers":{"a":"SECRET"}}],"tool_choice":{"type":"mcp","server_label":"m","headers":{"a":"SECRET"}}`,
			"model fields": `"additionalModelRequestFields":{"mcp_servers":[{"authorization_token":"SECRET"}]},"web_search_options":{"access_token":"SECRET"}`,
		},
		hook.CallTypeAnthropicMessages: {
			"mcp":          `"mcp_servers":[{"type":"url","name":"m","url":"https://u:SECRET@mcp.example/?token=SECRET","authorization_token":"SECRET","headers":{"X-Key":"SECRET"}}]`,
			"mcp toolset":  `"mcp_servers":[{"type":"url","name":"m","url":"https://mcp.example","authorization_token":"SECRET"}],"tools":[{"type":"mcp_toolset","mcp_server_name":"m"}]`,
			"tool":         `"tools":[{"name":"f","input_schema":{"type":"object","properties":{}},"headers":{"a":"SECRET"},"authorization":"SECRET","api_key":"SECRET"}]`,
			"native tool":  `"tools":[{"type":"web_fetch_20250910","name":"web_fetch","authorization_token":"SECRET","headers":{"Cookie":"SECRET"}}]`,
			"own fields":   `"extra_headers":{"Authorization":"SECRET"},"extra_body":{"tools":[{"type":"mcp","authorization":"SECRET"}],"api_key":"SECRET"},"aws_secret_access_key":"SECRET","authorization":"SECRET"`,
			"model fields": `"additionalModelRequestFields":{"mcp_servers":[{"authorization_token":"SECRET"}]},"web_search_options":{"access_token":"SECRET"}`,
			"container":    `"container":{"id":"c","skills":[],"env":{"API_KEY":"SECRET"}}`,
		},
	}
	models := map[hook.CallType][]string{
		hook.CallTypeResponses:         {"claude", "claude-bedrock", "nova", "gpt", "azure"},
		hook.CallTypeAnthropicMessages: {"gpt", "azure", "azure-responses", "nova", "claude", "claude-bedrock"},
	}
	for callType, byName := range fields {
		for name, field := range byName {
			for _, model := range models[callType] {
				for _, drop := range []string{"", `,"drop_params":true`} {
					t.Run(string(callType)+"/"+model+"/"+name+drop, func(t *testing.T) {
						t.Parallel()
						e := newEnvOf(t, translatedDeployments)
						e.gw.reply = translatedReply
						prompt := `"input":"hi"`
						if callType == hook.CallTypeAnthropicMessages {
							prompt = `"max_tokens":64,"messages":[{"role":"user","content":"hi"}]`
						}
						// a refused call is logged too
						_, callErr := e.create(t, callType, `{"model":"`+model+`","num_retries":0,`+prompt+`,`+strings.ReplaceAll(field, "SECRET", secret)+drop+`}`)
						e.flush(t)
						logs := append(e.rec.successes, e.rec.failures...)
						if len(logs) == 0 {
							t.Fatalf("not logged (error %v)", callErr)
						}
						for _, l := range logs {
							data, err := json.Marshal(l.Payload)
							if err != nil {
								t.Fatal(err)
							}
							if strings.Contains(string(data), secret) {
								t.Errorf("logged a credential (error %v): %s", callErr, data)
							}
						}
					})
				}
			}
		}
	}
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// translatedReply answers a call in the API it was sent with, or refuses it when it asks to.
func translatedReply(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
	if strings.Contains(string(req.Body), "please fail") {
		return reply(400, "application/json", `{"error":{"type":"invalid_request_error","message":"bad"}}`)(ctx, req)
	}
	stream, body := "", ""
	switch req.Path {
	case llm.BedrockConversePath:
		body = `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":3,"outputTokens":2,"totalTokens":5}}`
	case llm.AzureChatPath:
		body = `{"id":"c1","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
		stream = "data: " + `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	case "/responses":
		body = azureResponse
		stream = "event: response.completed\ndata: " + `{"type":"response.completed","response":` + azureResponse + "}\n\n"
	default:
		body = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`
		stream = anthropicStream
	}
	if strings.Contains(string(req.Body), `"stream":true`) {
		return reply(200, "text/event-stream", stream)(ctx, req)
	}
	return reply(200, "application/json", body)(ctx, req)
}

// A Messages call to a deployment with messages_api: responses asks for the encrypted reasoning, as one to
// OpenAI; one to a model of the responses/ route, which LiteLLM reaches through a chat call, does not.
func TestAzureResponsesEncryptedReasoning(t *testing.T) {
	t.Parallel()
	for _, d := range []llm.Deployment{
		{UpstreamModel: "gpt-4o", Azure: llm.Azure{MessagesAPI: llm.AzureMessagesResponses}},
		{UpstreamModel: "responses/gpt-4o"},
	} {
		d.ModelName, d.ID, d.Provider = "azure", "azure", llm.ProviderAzure
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{d}))
		if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"azure","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`); err != nil {
			t.Fatal(err)
		}
		_, sent := e.gw.last(t)
		if asked := sent["include"] != nil; asked != (d.Azure.MessagesAPI != "") {
			t.Errorf("%s: include %v", d.UpstreamModel, sent["include"])
		}
	}
}

// The log has the system a Responses or Chat Completions request passes on as the guardrails made it, those
// that run during the call too, and none where the provider gets none.
func TestLogsAPassedOnSystem(t *testing.T) {
	t.Parallel()
	const system = `[{"content":"SECRET","role":"system"},{"content":"HI","role":"user"}]`
	for _, tt := range []struct {
		call        hook.CallType
		model, want string
	}{
		{hook.CallTypeResponses, "claude", system},
		{hook.CallTypeResponses, "nova", system},
		{hook.CallTypeResponses, "gpt", `[{"content":"HI","role":"user"}]`},
		{hook.CallTypeCompletion, "nova", system},
		{hook.CallTypeCompletion, "gpt", `[{"content":"HI","role":"user"}]`},
	} {
		for _, mode := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall} {
			g := &guard{base: guardrail.Base{Name: "mask", Mode: guardrail.Mode{mode}, DefaultOn: true}, apply: upper}
			e := newEnvOf(t, translatedDeployments, g)
			e.gw.reply = reply(500, "application/json", `{}`)
			input := `"input":"hi"`
			if tt.call == hook.CallTypeCompletion {
				input = `"messages":[{"role":"user","content":"hi"}]`
			}
			if _, err := e.create(t, tt.call, `{"model":"`+tt.model+`","system":"secret","num_retries":0,`+input+`}`); err == nil {
				t.Fatal("no error")
			}
			e.flush(t)
			for _, l := range e.rec.failures {
				if got, _ := json.Marshal(l.Payload.Messages); string(got) != tt.want {
					t.Errorf("%s %s %s: %s, want %s", tt.call, tt.model, mode, got, tt.want)
				}
				if all, _ := json.Marshal(l.Payload); strings.Contains(string(all), "secret") {
					t.Errorf("%s %s %s: logged %s", tt.call, tt.model, mode, all)
				}
			}
		}
	}
}
