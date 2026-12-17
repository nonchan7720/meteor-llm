package router

import (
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

// failed counts a call the deployment failed, and cools it down when LiteLLM's rule says so.
func (r *Router) failed(ctx context.Context, d llm.Deployment, f Failure, message string) {
	if f.unsent {
		return
	}
	now := r.now()
	calls, failures := r.state.Outcome(ctx, d.ID, true, now)
	if !r.coolsDown(f) {
		return
	}
	cooldown := r.cooldownTime(d, f)
	if cooldown <= 0 {
		return
	}
	if !r.ruleSays(ctx, d, f, cooldown, calls, failures, now) {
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

// coolsDown is whether a failure may cool its deployment down at all: of the client errors only a
// rate limit, a credential, payment, a model not found and a timeout do; a provider that did not
// answer does not.
func (r *Router) coolsDown(f Failure) bool {
	if r.settings.DisableCooldowns || f.final || f.connection() {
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

// cooldownTime is how long the deployment sits out: its own cooldown_time, else what the provider
// asked for, else the router's.
func (r *Router) cooldownTime(d llm.Deployment, f Failure) time.Duration {
	if d.Routing.CooldownTime != nil {
		return *d.Routing.CooldownTime
	}
	if f.RetryAfter > 0 {
		return time.Duration(int64(f.RetryAfter.Seconds())) * time.Second
	}
	return r.settings.CooldownTime
}

// LiteLLM's ratio rule cools a deployment down once most of a minute's calls fail.
const (
	ratioMinCalls        = 5
	singleMinCalls       = 1000
	singleDeploymentSize = 1
)

// ruleSays is LiteLLM's cooldown rule: by failure ratio when no allowed_fails is configured, else by
// counting failures within the cooldown window.
func (r *Router) ruleSays(ctx context.Context, d llm.Deployment, f Failure, cooldown time.Duration, calls, failures int, now time.Time) bool {
	single := len(r.groups[d.ModelName]) == singleDeploymentSize
	status := cmpStatus(f)
	if single && status == http.StatusPaymentRequired {
		return false
	}
	if d.Routing.AllowedFails != nil {
		return r.counted(ctx, d, f, *d.Routing.AllowedFails, cooldown, now)
	}
	if !r.settings.AllowedFailsSet {
		switch {
		case status == http.StatusTooManyRequests && !single:
			return true
		case failures == calls && calls >= singleMinCalls:
			return true
		case failures*2 > calls && calls >= ratioMinCalls && !single:
			return true
		}
		return !f.retryStatus()
	}
	if single && !r.hasFallbacks(d.ModelName) {
		return false
	}
	return r.counted(ctx, d, f, r.settings.AllowedFails, cooldown, now)
}

// counted counts the failure and says whether it is one more than allowed.
func (r *Router) counted(ctx context.Context, d llm.Deployment, f Failure, allowed int, window time.Duration, now time.Time) bool {
	suffix := f.Class
	if suffix == "" {
		suffix = "generic"
	}
	if window <= 0 {
		window = DefaultCooldownTime
	}
	return r.state.AddFailure(ctx, "deployment:"+d.ID+":allowed_fails:"+suffix, window, now) > allowed
}

// hasFallbacks is whether the group falls back anywhere.
func (r *Router) hasFallbacks(group string) bool {
	return len(r.settings.Fallbacks[group]) > 0 || len(r.settings.Fallbacks[Generic]) > 0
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
