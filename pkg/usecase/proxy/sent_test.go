package proxy_test

import (
	"context"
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
