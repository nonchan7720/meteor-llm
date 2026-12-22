package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// A request the gateway translates itself is logged as it says it sent it, and where: whether the provider
// answers, fails or streams.
func TestLogsWhatTheGatewaySent(t *testing.T) {
	t.Parallel()
	deployments := llm.NewDeployments([]llm.Deployment{
		{ModelName: "claude", ID: "br-dep", Provider: llm.ProviderBedrock, UpstreamModel: "anthropic.claude-3-haiku-20240307-v1:0"},
	})
	const url = "https://bedrock.example/model/m/invoke"
	answer := reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	for name, c := range map[string]struct {
		stream string
		reply  func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)
		failed bool
	}{
		"answer": {reply: answer},
		"stream": {stream: `"stream":true,`, reply: reply(200, "text/event-stream", anthropicStream)},
		"failure": {failed: true, reply: func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			return nil, errors.New("down")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvOf(t, deployments)
			e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				req.Sent.URL = url
				req.Sent.Request = map[string]any{"messages": []any{"sent"}, "max_tokens": 8}
				resp, err := c.reply(ctx, req)
				if resp != nil {
					resp.URL = url
				}
				return resp, err
			}
			_, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude",`+c.stream+`"max_tokens":8,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`)
			if (err != nil) != c.failed {
				t.Fatal(err)
			}
			e.flush(t)
			logs := e.rec.successes
			if c.failed {
				logs = e.rec.failures
			}
			if len(logs) == 0 {
				t.Fatal("not logged")
			}
			for _, l := range logs {
				p := l.Payload
				if m, _ := p.Messages.([]any); len(m) != 1 || m[0] != "sent" {
					t.Errorf("messages %v", p.Messages)
				}
				if _, ok := p.ModelParameters["speed"]; ok || p.APIBase != url {
					t.Errorf("model_parameters %v, api_base %q", p.ModelParameters, p.APIBase)
				}
			}
		})
	}
}

// A Messages call another API serves is logged with the parameters of the call LiteLLM makes of it, and
// one of Anthropic's own without those its model does not take.
func TestLogsMessagesParameters(t *testing.T) {
	t.Parallel()
	deployments := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-x"},
		{ModelName: "nova", ID: "nova-dep", Provider: llm.ProviderBedrock, UpstreamModel: "us.amazon.nova-lite-v1:0"},
		{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x"},
	})
	for body, want := range map[string]string{
		`{"model":"gpt","max_tokens":8,`:                   `{"include":["reasoning.encrypted_content"],"max_output_tokens":16}`,
		`{"model":"gpt","max_tokens":8,"stream":true,`:     `{"include":["reasoning.encrypted_content"],"max_output_tokens":16,"stream":true}`,
		`{"model":"nova","max_tokens":8,"stream":false,`:   `{"max_tokens":8}`,
		`{"model":"nova","max_tokens":8,"stream":true,`:    `{"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`,
		`{"model":"claude","max_tokens":8,"speed":"fast",`: `{"max_tokens":8,"stream":false}`,
	} {
		e := newEnvOf(t, deployments)
		e.gw.reply = reply(500, "application/json", `{}`)
		if _, err := e.create(t, hook.CallTypeAnthropicMessages, body+`"drop_params":true,"messages":[{"role":"user","content":"hi"}]}`); err == nil {
			t.Fatal("no error")
		}
		e.flush(t)
		if len(e.rec.failures) == 0 {
			t.Fatalf("%s: not logged", body)
		}
		for _, l := range e.rec.failures {
			if got, _ := json.Marshal(l.Payload.ModelParameters); string(got) != want {
				t.Errorf("%s: %s, want %s", body, got, want)
			}
		}
	}
}

// A Messages call of Anthropic's is billed at the speed the client asked for when the answer names none.
func TestBillsTheRequestedSpeed(t *testing.T) {
	t.Parallel()
	deployments := llm.NewDeployments([]llm.Deployment{
		{ModelName: "claude", ID: "claude-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-opus-4-8"},
	})
	costOf := func(speed, usage string) float64 {
		e := newEnvOf(t, deployments)
		e.gw.reply = reply(200, "application/json", `{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":1`+usage+`}}`)
		if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"claude",`+speed+`"max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`); err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		return e.rec.successes[0].Payload.ResponseCost
	}
	standard := costOf("", "")
	for _, c := range []struct {
		speed, usage string
		want         float64
	}{
		{`"speed":"fast",`, "", 2 * standard},
		{`"speed":"fast",`, `,"speed":"standard"`, standard},
		{"", `,"speed":"fast"`, 2 * standard},
	} {
		if got := costOf(c.speed, c.usage); standard == 0 || got != c.want {
			t.Errorf("%s answered %s: %v, want %v", c.speed, c.usage, got, c.want)
		}
	}
}
