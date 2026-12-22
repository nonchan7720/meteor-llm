package proxy

import (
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
