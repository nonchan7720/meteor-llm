package proxy

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/bodysafety"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// WithClientParams sets what clients may set for the deployment their call goes to (see CheckBody);
// without it, only what the deployments let them (configurable_clientside_auth_params).
func WithClientParams(r bodysafety.Rules) Option { return func(s *Proxy) { s.clientParams = r } }

// CheckBody is LiteLLM's check of a request body before it authenticates the caller
// (is_request_body_safe): nil, or the refusal of a body that sets what only the administrator may. It
// is a failed authentication, as LiteLLM's is: Refuse ends the call with it.
func (s *Proxy) CheckBody(in CallInput) error {
	rules := s.clientParams
	rules.Allows = s.allowsClientParam
	err := bodysafety.Check(in.Body, rules)
	if err == nil {
		return nil
	}
	return &hook.ProxyError{StatusCode: http.StatusUnauthorized, Type: "auth_error", Class: "ValueError",
		Message: "Authentication Error, " + err.Error(), Logged: err.Error()}
}

// allowsClientParam is whether every deployment a call to groups can reach, through the config's
// fallbacks too, lets clients set param to value (_allow_model_level_clientside_configurable_parameters).
// A group without deployments lets them set nothing. No provider here reads Vertex AI's fields, which
// only a group without deployments stands in the way of.
func (s *Proxy) allowsClientParam(groups []string, param string, value any, vertex bool) bool {
	seen := map[string]bool{}
	for queue := slices.Clone(groups); len(queue) > 0; queue = queue[1:] {
		group := queue[0]
		if seen[group] {
			continue
		}
		seen[group] = true
		deployments := s.deployments.Group(group)
		if len(deployments) == 0 {
			return false
		}
		if !vertex && slices.ContainsFunc(deployments, func(d llm.Deployment) bool { return !d.AllowsClientParam(param, value) }) {
			return false
		}
		queue = append(queue, s.router.FallbackGroups(group)...)
	}
	return true
}

// withCallParams is d as the call uses it: with the parameters of the client's body, of the tier an auto
// router chose, and of the fallbacks the attempt is made for (see llm.Deployment.ForCall).
func (c *call) withCallParams(ctx context.Context, d llm.Deployment) (llm.Deployment, error) {
	if c.internal || c.classifies != nil {
		// made for another call, with the deployment's own parameters
		if c.sys != nil {
			c.sys.extraHeaders, c.sys.setsHeaders = c.req.Body["extra_headers"]
		}
		return d.With(c.in.CallType, nil)
	}
	at, _ := router.AttemptingOf(ctx)
	d, over, err := d.ForCall(c.in.CallType, c.callSources(at.Overrides)...)
	if err != nil {
		return d, err
	}
	if c.sys != nil {
		// a System One call has its own reading of extra_headers (systemOneExtraHeaders), and none of headers
		c.sys.extraHeaders, c.sys.setsHeaders = over["extra_headers"]
		delete(over, "extra_headers")
		delete(over, "headers")
	}
	return d.With(c.in.CallType, over)
}

// ownDeployment is whether the call uses d with an endpoint or a key that is not d's: LiteLLM tells it by
// the call's parameters, here those that do not go to d (see llm.Deployment.ForCall) are none.
func (c *call) ownDeployment(d llm.Deployment, overrides []router.Override) bool {
	if c.internal || c.classifies != nil {
		return false
	}
	_, over, err := d.ForCall(c.in.CallType, c.callSources(overrides)...)
	// a call it refuses never goes to d
	return err != nil || llm.OwnDeployment(over)
}

// callSources are the parameters of the client's body, of the tier an auto router chose, and of the
// fallbacks the attempt is made for.
func (c *call) callSources(overrides []router.Override) []llm.CallSource {
	asked := c.s.deployments.Group(cmp.Or(c.routedGroup, c.req.Model))
	own := c.req.Body
	if c.tierParams != nil {
		own = c.ownParams
	}
	sources := []llm.CallSource{{Params: own, Group: asked, Client: true}, {Params: c.tierParams, Group: asked}}
	for _, o := range overrides {
		sources = append(sources, llm.CallSource{Params: o.Params, Group: c.s.deployments.Group(o.Group), Client: o.Request})
	}
	return sources
}
