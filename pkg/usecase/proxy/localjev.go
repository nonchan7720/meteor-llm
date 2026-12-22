package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions"
	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions/localjev"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// decideLocally answers the call on d, a LocalJev deployment, as LocalJev does: the questions are
// asked of d's model group in Chat Completions calls for a strict JSON schema, their answers
// decoded. The answer is a System One response, named for the model that answered last; its usage
// and cost are those of the chat calls of every LocalJev attempt of the call (c.localJev).
func (c *call) decideLocally(ctx context.Context, d llm.Deployment) (*llm.UpstreamResponse, error) {
	questions := make([]localjev.Question, 0)
	for _, q := range c.sys.call.Questions() {
		questions = append(questions, localjev.Question{Name: q.Name, Type: q.Type, Instructions: q.Instructions, Criteria: q.Criteria})
	}
	state := c.sys.call.State()
	cfg := localJevConfig(d)
	var seed uint32
	if cfg.Seed {
		var err error
		if seed, err = localjev.RequestSeed(state, questions); err != nil {
			return nil, localJevError(err)
		}
	}
	var answered string
	chat := func(ctx context.Context, body []byte) (any, error) {
		resp, p, ok, err := c.s.backendChat(ctx, c, body)
		if err != nil {
			return nil, err
		}
		if ok {
			c.localJev.add(p)
		}
		if m, _ := resp["model"].(string); m != "" {
			answered = m
		}
		return resp, nil
	}
	result, err := localjev.Decide(ctx, questions, state, seed, cfg, chat)
	c.completionStart = time.Now()
	// what this attempt used counts whether it answered or not: a later attempt's answer is the call's
	c.localJev.usage.Add(result.Usage)
	if err != nil {
		return nil, localJevError(err)
	}
	var model any
	if answered != "" {
		model = answered
	}
	out, err := json.Marshal(map[string]any{
		"model":   model,
		"answers": result.Answers,
		"usage":   map[string]any{"input_tokens": c.localJev.usage.InputTokens, "output_tokens": c.localJev.usage.OutputTokens},
	})
	if err != nil {
		return nil, err
	}
	c.sys.usage = &decisions.Usage{InputTokens: int64(c.localJev.usage.InputTokens), OutputTokens: int64(c.localJev.usage.OutputTokens)}
	return &llm.UpstreamResponse{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(out)),
	}, nil
}

// localJevSpend is what the LocalJev attempts of a call used and cost, the attempts that did not
// answer included: the chat calls are not billed on their own, so the call bills them, once each.
type localJevSpend struct {
	usage localjev.Usage
	// priced is what the chat calls cost, each priced on its own deployment with its discounts and
	// margins; ok once one was priced
	priced cost.Priced
	ok     bool
}

func (s *localJevSpend) add(p cost.Priced) {
	if s.ok {
		p = s.priced.Plus(p)
	}
	s.priced, s.ok = p, true
}

// settled is what the chat calls cost, nil when none was priced.
func (s *localJevSpend) settled() *cost.Priced {
	if !s.ok {
		return nil
	}
	p := s.priced
	return &p
}

// localJevConfig is how d asks its model group: LocalJev's defaults, with d's settings.
func localJevConfig(d llm.Deployment) localjev.Config {
	cfg := localjev.DefaultConfig(d.UpstreamModel)
	s := d.LocalJev
	for dst, v := range map[*int]*int{&cfg.MalformedRetries: s.MalformedRetries, &cfg.MaxTokens: s.MaxTokens,
		&cfg.QuestionsPerCall: s.QuestionsPerCall, &cfg.OutcomesPerCall: s.OutcomesPerCall} {
		if v != nil {
			*dst = *v
		}
	}
	if s.Temperature != nil {
		cfg.Temperature = *s.Temperature
	}
	cfg.Seed = s.Seed
	if s.ChatTemplateKwargs != nil {
		cfg.ChatTemplateKwargs = s.ChatTemplateKwargs
	}
	return cfg
}

// localJevError is the error of a LocalJev call: an answer that could not be read, after the
// retries, is the provider's failure (as LiteLLM's DecisionsResponseValidationError is a
// typesafe deployment's), for the router to retry; a chat call's error is that call's.
func localJevError(err error) error {
	var malformed *localjev.MalformedOutputError
	var protocol *localjev.ProtocolError
	if errors.As(err, &malformed) || errors.As(err, &protocol) {
		return &hook.ServiceError{Service: string(llm.ProviderLocalJev), StatusCode: http.StatusInternalServerError,
			Class: "InternalServerError", Message: "LocaljevException - " + err.Error(), Type: "internal_server_error"}
	}
	return err
}

// backendChat sends body, a Chat Completions call, to the model group it names for parent, a LocalJev
// call: through the router and the translation to the API of the deployment picked, as a client's
// call goes. It is part of parent, which logs and bills it: it runs no hooks or guardrails of its
// own, is not cached, logged or charged. ok is whether its answer was priced.
func (s *Proxy) backendChat(ctx context.Context, parent *call, body []byte) (resp map[string]any, priced cost.Priced, ok bool, err error) {
	c := s.newCall(CallInput{
		CallType: hook.CallTypeCompletion, Route: "/v1/chat/completions", Body: body, Header: http.Header{},
		Host: parent.in.Host, Auth: parent.in.Auth, RequesterIP: parent.in.RequesterIP,
	})
	c.internal = true
	if err := c.parse(); err != nil {
		return nil, cost.Priced{}, false, err
	}
	rc, err := c.routerCall()
	if err != nil {
		return nil, cost.Priced{}, false, err
	}
	c.stream = &clientStream{c: c}
	res, err := s.router.Run(ctx, rc, c.attemptStream)
	if err != nil {
		return nil, cost.Priced{}, false, err
	}
	c.done = res.Done
	defer res.Done(router.Outcome{})
	plain := c.plain
	defer func() { _ = plain.Body.Close() }()
	raw, err := io.ReadAll(plain.Body)
	if err != nil {
		return nil, cost.Priced{}, false, unreachable(ctx, c.deployment.Provider, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&resp); err != nil || resp == nil {
		return nil, cost.Priced{}, false, &hook.ServiceError{Service: string(c.deployment.Provider), StatusCode: http.StatusInternalServerError,
			Class: "InternalServerError", Message: "the chat completion is no JSON object"}
	}
	if c.bridge != nil {
		if c.bridge.answeredModel != nil {
			c.answeredModel = c.bridge.answeredModel(resp)
		}
		if resp, err = c.bridge.response(resp, c.req.Body, c.req.Model, c.deployment.UpstreamModel); err != nil {
			return nil, cost.Priced{}, false, err
		}
	}
	c.done(c.answered(resp))
	c.response = resp
	priced, ok = c.cost()
	return resp, priced, ok, nil
}
