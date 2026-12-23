// Package complexityrouter ports LiteLLM's complexity router (an auto_router/complexity_router
// deployment): a request to the router's model group is classified into a tier, and sent to a
// model group of that tier. meteor-llm classifies with Jev (classifier_type jev: a System One
// choice question to TypeSafe, or to a typesafe or localjev deployment) or with LiteLLM's weighted
// heuristic scorer, which is also what a failed Jev call falls back to.
package complexityrouter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
)

// Env is what a router reads of the proxy.
type Env struct {
	// Classify sends the tier question to Jev: to the deployment group JevConfig.DeploymentName
	// names, or to TypeSafe directly. The context carries the classifier's timeout.
	Classify func(ctx context.Context, q Question) (*Answer, error)
	// Targets are the System One models the question may go to, which bound its size.
	Targets []Target
	// OutputCeiling is the longest output of every deployment of the model group, false when one
	// of them has no known limit.
	OutputCeiling func(group string) (int, bool)
	// CountTokens counts cl100k_base tokens, as LiteLLM's token counter does for typesafe models.
	CountTokens func(string) int
	// Price is the cost of a direct call's usage on the TypeSafe model, false when the cost map has no
	// price for it.
	Price func(model string, input, output int64) (float64, bool)
	// Intn picks a pool's model; nil for math/rand.
	Intn func(n int) int
	// Baseline is told the model groups the router's savings baseline is derived from (see
	// baselineGroups), when its first routing decision is made; nil for no one.
	Baseline func(groups []string)
	// TierOrder is the order of the config's tiers mapping, which a custom tier set's baseline
	// groups follow.
	TierOrder []string
}

// Router routes the requests to one complexity router's model group.
type Router struct {
	// Name is the router's model group (routing_decision.router_model_name).
	Name    string
	Config  *Config
	env     Env
	breaker *breaker
	// baseline is the derivation of the savings baseline, once for the router's lifetime
	baseline sync.Once
	// baselined is closed once it was derived
	baselined chan struct{}
}

// New returns the router of the model group name.
func New(name string, c *Config, env Env) *Router {
	r := &Router{Name: name, Config: c, env: env, baselined: make(chan struct{})}
	if c.Jev != nil && c.Jev.Breaker {
		r.breaker = newBreaker(c.Jev.Cooldown)
	}
	if r.env.Intn == nil {
		r.env.Intn = rand.IntN
	}
	return r
}

// Decision is where a request is routed and why.
type Decision struct {
	// Group is the model group the request goes to.
	Group string
	// Params are the request parameters the tier sets (a tier entry's, and the output limit).
	Params map[string]any
	// Tier is the tier decided, "" for none; Cause why; Score the heuristic's score, nil for none.
	Tier  string
	Cause string
	Score *float64
	// ClassifierCost is what the classifier call cost, nil when it is unknown.
	ClassifierCost *float64
	// Record is the routing decision as LiteLLM logs it (metadata.routing_decision).
	Record map[string]any
}

// classification is how a request was classified (ClassificationOutcome).
type classification struct {
	tier          string
	score         *float64
	signals       []string
	cause         string
	failure       string
	errorType     string
	verdict       *verdict
	telemetry     map[string]any
	defaultModel  bool
	classifierFee *float64
}

// Route decides the request's model group (async_pre_routing_hook). A nil decision leaves the
// request to the router's own model group, as LiteLLM does when the request has no conversation.
func (r *Router) Route(ctx context.Context, req Request) *Decision {
	c := r.Config
	msgs := messages(req)
	if len(msgs) == 0 {
		return nil
	}
	markers := c.markers(req)
	cont := continuing(msgs)
	ask := currentAsk(msgs, markers)
	if ask == "" {
		params := r.tierParams("", c.DefaultModel, req.Body)
		d := r.decision(ctx, c.DefaultModel, "default_fallback", cont, params)
		return &Decision{Group: c.DefaultModel, Params: params, Cause: "default_fallback", Record: d}
	}
	system, hasSystem := systemPrompt(msgs)
	newest := newestAsk(msgs, markers)
	keyword := ""
	if newest != "" {
		for _, k := range c.EscalationKeywords {
			if strings.Contains(newest, k) {
				keyword = k
				break
			}
		}
	}
	var out classification
	sentinel := r.housekeeping(newest, req)
	if tier := c.cheapestWithModels(); sentinel != "" && tier != "" {
		out = classification{tier: tier, signals: []string{"housekeeping"}, cause: "housekeeping"}
	} else {
		var sys *string
		if hasSystem {
			sys = &system
		}
		out = r.classify(ctx, req, ask, sys, msgs, markers)
	}
	if out.defaultModel {
		// the default model takes the request as it is: no tier, no escalation
		params := r.tierParams("", c.DefaultModel, req.Body)
		rec := r.decision(ctx, c.DefaultModel, out.cause, cont, params)
		r.addOutcome(rec, out, keyword, false, "")
		return &Decision{Group: c.DefaultModel, Params: params, Cause: out.cause, ClassifierCost: out.classifierFee, Record: rec}
	}
	tier := out.tier
	if keyword != "" {
		tier = c.escalate(tier)
	}
	escalated := tier != out.tier
	if escalated {
		out.signals = append(out.signals, "escalation")
	}
	group := r.pick(tier)
	params := r.tierParams(tier, group, req.Body)
	rec := r.decision(ctx, group, out.cause, cont, params)
	matched := ""
	if out.cause == "housekeeping" {
		matched = sentinel
	}
	rec["tier"] = tier
	if c.Definitions == nil {
		if l := c.label(Tier(tier)); l != tier {
			rec["tier_label"] = l
		}
	}
	r.addOutcome(rec, out, keyword, escalated, matched)
	return &Decision{Group: group, Params: params, Tier: tier, Cause: out.cause, Score: out.score,
		ClassifierCost: out.classifierFee, Record: rec}
}

// housekeeping is the client housekeeping sentinel of the request, "" for none: Claude Code's
// auxiliary request class, or a title or summary prompt on the newest ask.
func (r *Router) housekeeping(newest string, req Request) string {
	c := r.Config
	if !c.Housekeeping {
		return ""
	}
	if strings.ToLower(trimPySpace(req.RequestClass)) == "auxiliary" {
		return "x-claude-code-request-class: auxiliary"
	}
	if newest == "" {
		return ""
	}
	for _, s := range append(slices.Clip(housekeepingSentinels), c.HousekeepingPatterns...) {
		if strings.Contains(newest, s) {
			return s
		}
	}
	return ""
}

// housekeepingSentinels are the prompts clients send for titles and summaries (HOUSEKEEPING_ASK_SENTINELS).
var housekeepingSentinels = []string{
	"Write the title in the predominant language of the session",
	"You are coming up with a succinct title for a coding session",
	"Describe your most recent action in 3-5 words using present tense",
	"[SUGGESTION MODE: Suggest what the user might naturally type next into Claude Code.]",
}

// decision is the routing decision's common fields. The first decision derives the router's
// savings baseline (savings_baseline, which _build_routing_decision reads, derived on first use
// and pinned): the calls wait for it, each no longer than its client does.
func (r *Router) decision(ctx context.Context, group, cause string, cont bool, params map[string]any) map[string]any {
	if r.env.Baseline != nil {
		r.baseline.Do(func() {
			go func() {
				defer close(r.baselined)
				defer func() {
					// it is no call's own: the calls go on without it, and the process does too
					if p := recover(); p != nil {
						slog.Error("deriving the savings baseline of a complexity router panicked", "router", r.Name, "panic", p)
					}
				}()
				r.env.Baseline(r.baselineGroups())
			}()
		})
		select {
		case <-r.baselined:
		case <-ctx.Done():
		}
	}
	d := map[string]any{"router_model_name": r.Name, "router_type": "complexity", "routed_model": group, "cause": cause,
		"conversation_continuing": cont}
	if len(params) > 0 {
		d["tier_litellm_params"] = params
	}
	return d
}

// baselineGroups are the model groups the savings baseline is derived from (_hardest_tier_models):
// with the built-in tiers, the pool of the most severe tier that has one; with a custom tier set,
// which has no severity order, the models of every tier, each once, in the order of the config's
// tiers mapping.
func (r *Router) baselineGroups() []string {
	c := r.Config
	var out []string
	if c.Definitions != nil {
		for _, tier := range r.env.TierOrder {
			for _, m := range c.Pools[tier] {
				if !slices.Contains(out, m.Group) {
					out = append(out, m.Group)
				}
			}
		}
		return out
	}
	for _, tier := range slices.Backward(c.activeTiers()) {
		if pool := c.Pools[string(tier)]; len(pool) > 0 {
			for _, m := range pool {
				out = append(out, m.Group)
			}
			return out
		}
	}
	return nil
}

// addOutcome adds the classification's facts to a decision (_build_routing_decision and
// _with_classifier_forecast): optional facts are omitted, never null.
func (r *Router) addOutcome(d map[string]any, out classification, keyword string, escalated bool, matched string) {
	if out.failure != "" {
		d["classifier_failure_reason"] = out.failure
	}
	if out.errorType != "" {
		d["classifier_error_type"] = out.errorType
	}
	if out.score != nil {
		d["score"] = *out.score
		d["tier_boundaries"] = r.Config.Heuristic.Boundaries()
		d["reasoning_override_min_score"] = r.Config.Heuristic.ReasoningOverrideMinScore()
	}
	if len(out.signals) > 0 {
		d["signals"] = out.signals
	}
	if matched != "" {
		d["matched_keyword"] = matched
	}
	if keyword != "" {
		d["escalation_keyword"] = keyword
		d["escalated"] = escalated
	}
	if v := out.verdict; v != nil && out.cause == "jev_classifier" {
		d["classifier_model"] = v.provider + "/" + v.model
	}
	if out.classifierFee != nil {
		d["classifier_cost"] = *out.classifierFee
	}
	maps.Copy(d, out.telemetry)
	if v := out.verdict; v != nil {
		probs := make(map[string]any, len(v.probabilities))
		for _, p := range v.probabilities {
			probs[p.label] = p.p
		}
		d["classifier_probabilities"] = probs
		if v.confidence != nil {
			d["classifier_confidence"] = *v.confidence
		}
	}
}

// classify classifies the ask with the router's classifier.
func (r *Router) classify(ctx context.Context, req Request, ask string, system *string, msgs []map[string]any, markers [][2]string) classification {
	if r.Config.Classifier != ClassifierJev {
		return r.scored(ask)
	}
	return r.askJev(ctx, req, ask, system, msgs, markers)
}

// scored is the heuristic scorer's classification of the ask.
func (r *Router) scored(ask string) classification {
	s := r.Config.Heuristic.Score(ask)
	score := s.Score
	return classification{tier: string(s.Tier), score: &score, signals: s.Signals, cause: s.Cause}
}

// askJev classifies the ask with Jev (_jev_classifier_outcome).
func (r *Router) askJev(ctx context.Context, req Request, ask string, system *string, msgs []map[string]any, markers [][2]string) classification {
	c, j := r.Config, r.Config.Jev
	if encryptedTask(req, markers) {
		return r.failed(ask, "unsupported_input", "", false)
	}
	keys, criteria := c.criteria()
	instructions := j.Instructions
	if instructions == "" {
		instructions = defaultJevInstructions
	}
	if isClaudeCode(req.UserAgent) {
		system = nil
	}
	build := func(prompt string, sys *string) Question {
		return Question{State: c.payload(prompt, sys, ask, msgs, markers), Model: j.Model, Instructions: instructions,
			CriteriaKeys: keys, Criteria: criteria}
	}
	fitted := fit(build, ask, system, r.env.Targets, r.env.CountTokens)
	if fitted.question == nil {
		out := r.failed(ask, "unsupported_input", "", false)
		out.telemetry = fitted.telemetry
		return out
	}
	permit := 0
	if r.breaker != nil {
		var ok bool
		if permit, ok = r.breaker.acquire(); !ok {
			out := r.failed(ask, "circuit_open", "", true)
			out.telemetry = fitted.telemetry
			return out
		}
	}
	v, requestEnded, err := r.call(ctx, *fitted.question)
	if err != nil {
		// a request that ended first (its deadline, or the client gone) is LiteLLM's cancelled task:
		// a failure that is not the classifier's timeout, which leaves a closed breaker closed
		timeout := isTimeout(err) && !requestEnded
		if r.breaker != nil {
			r.breaker.failure(permit, timeout)
		}
		reason, class := failureOf(err)
		out := r.failed(ask, reason, class, false)
		out.telemetry = fitted.telemetry
		return out
	}
	tier, _ := c.resolveTier(v.label)
	if r.breaker != nil {
		r.breaker.success(permit)
	}
	signals := []string{"jev-classifier:" + tier}
	if v.confidence != nil {
		signals = append(signals, fmt.Sprintf("jev-confidence=%.6f", *v.confidence))
	}
	for _, p := range v.probabilities {
		signals = append(signals, fmt.Sprintf("tier-probability:%s=%.6f", p.label, p.p))
	}
	return classification{tier: tier, signals: signals, cause: "jev_classifier", verdict: v, telemetry: fitted.telemetry,
		classifierFee: v.cost}
}

// errClassifierTimeout is the cause of a classifier call its own timeout ended.
var errClassifierTimeout = errors.New("the classifier timed out")

// call asks Jev the question within the classifier's timeout and reads its verdict. requestEnded
// reports that the request's context ended the call before the classifier's timeout did: the
// context's cause is fixed by whichever ended it first, however late the call returns.
func (r *Router) call(ctx context.Context, q Question) (v *verdict, requestEnded bool, err error) {
	c, j := r.Config, r.Config.Jev
	callCtx, cancel := context.WithTimeoutCause(ctx, j.Timeout, errClassifierTimeout)
	defer cancel()
	ans, err := r.env.Classify(callCtx, q)
	if err == nil && callCtx.Err() != nil {
		err = callCtx.Err()
	}
	if err != nil {
		ended := callCtx.Err() != nil && !errors.Is(context.Cause(callCtx), errClassifierTimeout)
		return nil, ended, err
	}
	v, err = r.verdict(c, ans)
	return v, false, err
}

// verdict reads Jev's answer to the tier question.
func (r *Router) verdict(c *Config, ans *Answer) (*verdict, error) {
	j := c.Jev
	answers, model, usage, err := parseAnswer(ans.Body)
	if err != nil {
		return nil, err
	}
	v, ok := answers["tier"]
	if !ok {
		return nil, errValue("Jev response is missing the 'tier' answer")
	}
	tier, ok := c.resolveTier(v.label)
	if !ok {
		return nil, errValue(fmt.Sprintf("Jev classifier returned unknown tier %q", v.label))
	}
	if len(c.Pools[tier]) == 0 {
		return nil, errValue(fmt.Sprintf("Jev classifier returned tier %q, which has no models configured", tier))
	}
	v.model = model
	if v.model == "" {
		v.model = j.Model
	}
	if j.DeploymentName != "" {
		v.cost, v.provider = ans.Cost, ans.Provider
		if v.provider == "" {
			v.provider = "typesafe"
		}
		return v, nil
	}
	v.provider = "typesafe"
	if ans.Cost != nil {
		// the proxy priced the call itself
		v.cost = ans.Cost
		return v, nil
	}
	if usage != nil && r.env.Price != nil {
		if cost, ok := r.env.Price(v.model, usage[0], usage[1]); ok {
			v.cost = &cost
		}
	}
	return v, nil
}

func isTimeout(err error) bool {
	var ce *ClassifierError
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ce) && ce.Timeout)
}

// failureOf is a failed call's failure reason and exception class.
func failureOf(err error) (reason, class string) {
	var ce *ClassifierError
	var ve errValidation
	var value errValue
	switch {
	case errors.As(err, &ce):
		if ce.Timeout {
			return "timeout", ce.Class
		}
		return "classifier_error", ce.Class
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", "TimeoutError"
	case errors.As(err, &ve):
		return "invalid_response", "ValidationError"
	case errors.As(err, &value):
		return "classifier_error", "ValueError"
	}
	return "classifier_error", "Exception"
}

// failed is where a request goes when the classifier gave no tier (_classifier_failure_outcome):
// a custom tier set's fallback tier, the default model, or the heuristic scorer's tier.
func (r *Router) failed(ask, reason, class string, circuitOpen bool) classification {
	c := r.Config
	var out classification
	switch {
	case c.FallbackTier != "":
		out = classification{tier: c.FallbackTier, signals: []string{"classifier-fallback:" + c.FallbackTier}, cause: "classifier_fallback"}
	case c.FallbackToDefault:
		out = classification{tier: r.tierOfDefault(), signals: []string{"classifier-failed:default-model"}, cause: "default_model_fallback",
			defaultModel: true}
	default:
		out = r.scored(ask)
	}
	if circuitOpen {
		out.signals = append(out.signals, "classifier-circuit-open")
	}
	out.failure, out.errorType = reason, class
	return out
}

// tierOfDefault is the tier whose pool holds the default model, else MEDIUM.
func (r *Router) tierOfDefault() string {
	for _, name := range r.Config.tierNames() {
		for _, m := range r.Config.Pools[name] {
			if m.Group == r.Config.DefaultModel {
				return name
			}
		}
	}
	return string(TierMedium)
}

// pick is the model group of the tier: its model, a random one of its pool, or the default model
// when tiers has no key for it (get_model_for_tier).
func (r *Router) pick(tier string) string {
	pool, ok := r.Config.Pools[tier]
	switch {
	case !ok:
		return r.Config.DefaultModel
	case len(pool) == 1:
		return pool[0].Group
	case len(pool) == 0:
		return r.Config.DefaultModel
	}
	return pool[r.env.Intn(len(pool))].Group
}

// tierParams are the request parameters of group in the tier (_litellm_params_for_model): its tier
// entry's, with the output limit the mode sets unless the entry sets one.
func (r *Router) tierParams(tier, group string, body map[string]any) map[string]any {
	params := map[string]any{}
	if tier != "" {
		for _, m := range r.Config.Pools[tier] {
			if m.Group == group {
				maps.Copy(params, m.Params)
			}
		}
	}
	if r.Config.MaxTokens == MaxTokensOff {
		return params
	}
	for _, k := range outputLimitKeys {
		if _, ok := params[k]; ok {
			return params
		}
	}
	if r.env.OutputCeiling == nil {
		return params
	}
	ceiling, ok := r.env.OutputCeiling(group)
	if !ok {
		return params
	}
	if r.Config.MaxTokens == MaxTokensClamp {
		if caller, ok := callerOutputLimit(body); ok {
			ceiling = min(caller, ceiling)
		}
	}
	params["max_tokens"] = ceiling
	return params
}

// outputLimitKeys are the request's output limits, by API.
var outputLimitKeys = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

// callerOutputLimit is the smallest positive output limit the caller set (numbers or numeric
// strings; booleans are no limit).
func callerOutputLimit(body map[string]any) (int, bool) {
	least, found := 0, false
	for _, k := range outputLimitKeys {
		v, ok := body[k]
		if !ok {
			continue
		}
		if _, isBool := v.(bool); isBool {
			continue
		}
		n, ok := laxInt(v)
		if !ok || n <= 0 {
			continue
		}
		if !found || n < least {
			least, found = n, true
		}
	}
	return least, found
}
