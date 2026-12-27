package router

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// recoverable is whether a retry or a fallback may still take over a call whose attempt on d, as
// res, fails: LiteLLM's stream policy (can_retry or can_fall_back).
func (r *Router) recoverable(w *walk, lv level, d llm.Deployment, res Result) bool {
	return r.canRetry(w, d, lv, res) || r.canFallBack(w, lv)
}

// retryOnly is whether only a retry may take over a call whose attempt on d, as res, fails: its
// retries are not spent, and it has no fallback, content policy chain or context window chain it could
// still go to.
func (r *Router) retryOnly(w *walk, lv level, d llm.Deployment, res Result) bool {
	if !r.canRetry(w, d, lv, res) || r.canFallBack(w, lv) {
		return false
	}
	if w.call.DisableFallbacks {
		return true
	}
	_, contextWindow, _ := w.lists(r.settings)
	chain, ok := contextWindow.Lookup(w.lookup(lv)...)
	return !ok || !untried(w, lv, chain)
}

// canRetry is whether the level's retries are not spent: the budget of its first failure once one
// failed, else the most any failure could get.
func (r *Router) canRetry(w *walk, d llm.Deployment, lv level, res Result) bool {
	if res.Retries > 0 {
		return res.MaxRetries > res.Retries
	}
	if w.call.Unretried && lv.depth == 0 {
		return false
	}
	group := lv.group
	// only a stream's failure before its output is held back for
	ceiling, _ := r.budget(w.call, d, Failure{beforeOutput: true}, lv)
	if w.call.NumRetries == nil || *w.call.NumRetries != 0 {
		policy, ok := r.settings.GroupRetryPolicy[group]
		if !ok {
			policy = r.settings.RetryPolicy
		}
		for _, n := range policy {
			ceiling = max(ceiling, n)
		}
	}
	return ceiling > 0
}

// canFallBack is whether the level has somewhere to fall back to: a further order tier of its
// group, a content policy chain, or fallbacks it has not tried. A request's own list of groups counts
// whatever it holds, as LiteLLM's does.
func (r *Router) canFallBack(w *walk, lv level) bool {
	if w.call.DisableFallbacks {
		return false
	}
	if orders := r.orders(lv.group); len(orders) > 1 {
		current := orders[0]
		if lv.order != nil {
			current = *lv.order
		}
		if slices.ContainsFunc(orders, func(o int) bool { return o > current }) {
			return true
		}
	}
	fallbacks, _, contentPolicy := w.lists(r.settings)
	lookup := w.lookup(lv)
	if chain, ok := contentPolicy.Lookup(lookup...); ok && untried(w, lv, chain) {
		return true
	}
	if fallbacks.chain != nil {
		return true
	}
	chain, ok := fallbacks.Lookup(lookup...)
	return ok && untried(w, lv, chain)
}

// untried is whether chain names a group a fallback from lv could still go to: any, at the call's
// own level; deeper, one other than lv's and the call's.
func untried(w *walk, lv level, chain []Target) bool {
	if lv.depth == 0 {
		return true
	}
	return slices.ContainsFunc(chain, func(t Target) bool {
		return t.Group != lv.group && t.Group != w.call.Group
	})
}
