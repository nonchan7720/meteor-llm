package proxy

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/bodysafety"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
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

// withCallParams is d as the call uses it: with the parameters of the client's body, and those params,
// what a fallback overrides, laid over it (see llm.CallParams).
func (c *call) withCallParams(d llm.Deployment, params map[string]any) (llm.Deployment, error) {
	if c.internal || c.classifies != nil {
		// made for another call, with the deployment's own parameters
		return d, nil
	}
	c.firstProvider = cmp.Or(c.firstProvider, d.Provider)
	over := llm.CallParams(c.req.Body, params)
	if c.sys != nil {
		// a System One call has its own reading of extra_headers (systemOneExtraHeaders), and none of headers
		delete(over, "extra_headers")
		delete(over, "headers")
	}
	if _, ok := params["api_key"]; !ok && !d.KeepsCallerKey(c.callerKeyOwner(d), over) {
		delete(over, "api_key")
	}
	return d.With(c.in.CallType, over)
}

// callerKeyOwner is the provider the client's own api_key is meant for (_caller_key_owner): that of
// the model group it asked for; if that has several, the one the call was sent to first, but for its
// own deployments, which all get the key.
func (c *call) callerKeyOwner(d llm.Deployment) llm.Provider {
	group := cmp.Or(c.routedGroup, c.req.Model)
	deployments := c.s.deployments.Group(group)
	if len(deployments) > 0 && !slices.ContainsFunc(deployments, func(o llm.Deployment) bool { return o.Provider != deployments[0].Provider }) {
		return deployments[0].Provider
	}
	if d.ModelName == group {
		return ""
	}
	return c.firstProvider
}
