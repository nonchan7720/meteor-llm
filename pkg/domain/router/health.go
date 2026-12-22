package router

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// succeeded counts a call the deployment served.
func (r *Router) succeeded(ctx context.Context, d llm.Deployment) {
	r.state.Outcome(ctx, d.ID, false, r.now())
}

// failed counts a call the deployment failed, and cools it down when LiteLLM's rule says so. call
// is the request's cooldown_time, if it set one. A failure that is not the deployment's own does not
// count (LiteLLM's is_failure_outside_selected_deployment).
func (r *Router) failed(ctx context.Context, d llm.Deployment, f Failure, message string, call *time.Duration) {
	if f.unsent || f.final || f.outside {
		return
	}
	now := r.now()
	calls, failures := r.state.Outcome(ctx, d.ID, true, now)
	cooldown := r.cooldownTime(d, f, call)
	if !r.coolsDown(ctx, d, f, cooldown, outcomes{calls, failures}, now) {
		return
	}
	r.state.SetCooldown(ctx, d.ID, Cooldown{
		ExceptionReceived: mask(message),
		StatusCode:        strconv.Itoa(cmpStatus(f)),
		Timestamp:         float64(now.UnixNano()) / 1e9,
		CooldownTime:      cooldown.Seconds(),
	})
}

func cmpStatus(f Failure) int {
	if f.Status == 0 {
		return http.StatusInternalServerError
	}
	return f.Status
}

// coolable is LiteLLM's _is_cooldown_required: of the client errors only a rate limit, a
// credential, payment, a model not found and a timeout cool a deployment down; a provider that did
// not answer never does.
func coolable(f Failure) bool {
	if f.connection() {
		return false
	}
	status := cmpStatus(f)
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		switch status {
		case http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusPaymentRequired,
			http.StatusNotFound, http.StatusRequestTimeout:
			return true
		}
		return false
	}
	return true
}

// cooldownTime is how long the deployment sits out: its model_info's cooldown_time, else the
// request's, else its litellm_params', else what the provider asked for, else the router's. A
// deployment the router refused for its own limit sits out the router's.
func (r *Router) cooldownTime(d llm.Deployment, f Failure, call *time.Duration) time.Duration {
	if f.routerCooldown {
		return r.settings.CooldownTime
	}
	for _, c := range []*time.Duration{d.Routing.CooldownTime, call, d.Routing.ParamsCooldownTime} {
		if c != nil {
			return *c
		}
	}
	if f.RetryAfter > 0 {
		return f.RetryAfter
	}
	return r.settings.CooldownTime
}

// outcomes are a deployment's calls and failures this minute.
type outcomes struct{ calls, failures int }

// LiteLLM's ratio rule cools a deployment down once most of a minute's calls fail.
const (
	ratioMinCalls  = 5
	singleMinCalls = 1000
)

// coolsDown is LiteLLM's cooldown rule (_should_run_cooldown_logic and
// _should_cooldown_deployment): by counting failures when an allowed_fails or an allowed fails
// policy applies, else by the share of the minute's calls that failed. A group's only deployment
// without a fallback group cools down only by the ratio rule or by a policy that names the error.
func (r *Router) coolsDown(ctx context.Context, d llm.Deployment, f Failure, cooldown time.Duration, o outcomes, now time.Time) bool {
	ownFails, hasOwn := allowedFails(d.Routing.AllowedFailsPolicy, deploymentAllowedFailsFields, f)
	if cooldown <= 0 || r.settings.DisableCooldowns || !coolable(f) && !hasOwn {
		return false
	}
	status := cmpStatus(f)
	policyFails, hasPolicy := allowedFails(r.settings.AllowedFailsPolicy, allowedFailsFields, f)
	single := len(r.groups[d.ModelName]) == 1
	lone := single && !r.settings.Fallbacks.keyed(d.ModelName)
	if single && status == http.StatusPaymentRequired && !hasOwn && !hasPolicy {
		return false
	}
	if d.Routing.AllowedFailsPolicy != nil || d.Routing.AllowedFails != nil {
		if !hasOwn && lone && (d.Routing.AllowedFails != nil || !hasPolicy) {
			return false
		}
		allowed, suffix := r.settings.AllowedFails, ""
		switch {
		case hasOwn:
			allowed, suffix = ownFails, f.Class
		case d.Routing.AllowedFails != nil:
			allowed, suffix = *d.Routing.AllowedFails, "generic"
		case hasPolicy:
			allowed = policyFails
		}
		window := r.failsWindow()
		if c := cmp.Or(d.Routing.CooldownTime, d.Routing.ParamsCooldownTime); c != nil {
			window = *c
		}
		return r.count(ctx, d.ID, suffix, window, now) > allowed
	}
	if r.settings.AllowedFailsPolicy == nil && !r.settings.AllowedFailsSet {
		switch {
		case status == http.StatusTooManyRequests && !single:
			return true
		case o.failures == o.calls && o.calls >= singleMinCalls:
			return true
		case o.failures*2 > o.calls && o.calls >= ratioMinCalls && !single:
			return true
		}
		return !f.retryStatus()
	}
	if lone && !hasPolicy {
		return false
	}
	allowed := r.settings.AllowedFails
	if hasPolicy {
		allowed = policyFails
	}
	return r.count(ctx, d.ID, "", r.failsWindow(), now) > allowed
}

// failsWindow is how long a failure counts towards allowed_fails: the router's cooldown_time.
func (r *Router) failsWindow() time.Duration {
	if r.settings.CooldownTime <= 0 {
		return DefaultCooldownTime
	}
	return r.settings.CooldownTime
}

// count counts a failure of the deployment for window under LiteLLM's key, and returns the count.
func (r *Router) count(ctx context.Context, id, suffix string, window time.Duration, now time.Time) int {
	key := "deployment:" + id + ":allowed_fails"
	if suffix != "" {
		key += ":" + suffix
	}
	return r.state.AddFailure(ctx, key, window, now)
}

// mask cuts a failure's message short for the cooldown record, as LiteLLM does.
func mask(s string) string {
	const keep = 50
	runes := []rune(s)
	if len(runes) <= keep {
		return s
	}
	return string(runes[:keep]) + strings.Repeat("*", len(runes)-keep)
}
