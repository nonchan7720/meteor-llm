package bedrock

import (
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

const blocked = "BLOCKED"

// blockedAssessments lists the policies that BLOCKED, with what fired
// (BedrockGuardrail._extract_blocked_assessments). It returns plain JSON values so the error detail
// has the same shape as LiteLLM's.
func blockedAssessments(out *bedrockruntime.ApplyGuardrailOutput) []any {
	var result []any
	add := func(policy string, matches []any) {
		if len(matches) > 0 {
			result = append(result, map[string]any{"policy": policy, "matches": matches})
		}
	}
	for _, a := range out.Assessments {
		if a.TopicPolicy != nil {
			var m []any
			for _, t := range a.TopicPolicy.Topics {
				if string(t.Action) == blocked {
					m = append(m, map[string]any{"category": "topics", "name": deref(t.Name), "type": string(t.Type), "action": string(t.Action)})
				}
			}
			add("topicPolicy", m)
		}
		if a.ContentPolicy != nil {
			var m []any
			for _, f := range a.ContentPolicy.Filters {
				if string(f.Action) == blocked {
					m = append(m, map[string]any{"category": "filters", "type": string(f.Type), "confidence": string(f.Confidence), "filterStrength": string(f.FilterStrength), "action": string(f.Action)})
				}
			}
			add("contentPolicy", m)
		}
		if a.WordPolicy != nil {
			var m []any
			for _, w := range a.WordPolicy.CustomWords {
				if string(w.Action) == blocked {
					m = append(m, map[string]any{"category": "customWords", "match": deref(w.Match), "action": string(w.Action)})
				}
			}
			for _, w := range a.WordPolicy.ManagedWordLists {
				if string(w.Action) == blocked {
					m = append(m, map[string]any{"category": "managedWordLists", "type": string(w.Type), "match": deref(w.Match), "action": string(w.Action)})
				}
			}
			add("wordPolicy", m)
		}
		if a.SensitiveInformationPolicy != nil {
			var m []any
			for _, p := range a.SensitiveInformationPolicy.PiiEntities {
				if string(p.Action) == blocked {
					m = append(m, map[string]any{"category": "piiEntities", "type": string(p.Type), "match": deref(p.Match), "action": string(p.Action)})
				}
			}
			for _, r := range a.SensitiveInformationPolicy.Regexes {
				if string(r.Action) == blocked {
					m = append(m, map[string]any{"category": "regexes", "name": deref(r.Name), "regex": deref(r.Regex), "match": deref(r.Match), "action": string(r.Action)})
				}
			}
			add("sensitiveInformationPolicy", m)
		}
		if a.ContextualGroundingPolicy != nil {
			var m []any
			for _, f := range a.ContextualGroundingPolicy.Filters {
				if string(f.Action) == blocked {
					m = append(m, map[string]any{"category": "filters", "type": string(f.Type), "threshold": derefFloat(f.Threshold), "score": derefFloat(f.Score), "action": string(f.Action)})
				}
			}
			add("contextualGroundingPolicy", m)
		}
	}
	return result
}

// responseJSON is the ApplyGuardrail response in Bedrock's JSON shape (what LiteLLM records as the
// guardrail response).
func responseJSON(out *bedrockruntime.ApplyGuardrailOutput) map[string]any {
	outputs := make([]any, 0, len(out.Outputs))
	for _, o := range out.Outputs {
		outputs = append(outputs, map[string]any{"text": deref(o.Text)})
	}
	assessments := make([]any, 0, len(out.Assessments))
	for _, a := range out.Assessments {
		assessments = append(assessments, assessmentJSON(a))
	}
	m := map[string]any{
		"action":      string(out.Action),
		"outputs":     outputs,
		"assessments": assessments,
	}
	if out.ActionReason != nil {
		m["actionReason"] = *out.ActionReason
	}
	if u := out.Usage; u != nil {
		m["usage"] = map[string]any{
			"topicPolicyUnits":                    derefInt(u.TopicPolicyUnits),
			"contentPolicyUnits":                  derefInt(u.ContentPolicyUnits),
			"wordPolicyUnits":                     derefInt(u.WordPolicyUnits),
			"sensitiveInformationPolicyUnits":     derefInt(u.SensitiveInformationPolicyUnits),
			"sensitiveInformationPolicyFreeUnits": derefInt(u.SensitiveInformationPolicyFreeUnits),
			"contextualGroundingPolicyUnits":      derefInt(u.ContextualGroundingPolicyUnits),
		}
	}
	return m
}

func assessmentJSON(a types.GuardrailAssessment) map[string]any {
	m := map[string]any{}
	if a.TopicPolicy != nil {
		var topics []any
		for _, t := range a.TopicPolicy.Topics {
			topics = append(topics, map[string]any{"name": deref(t.Name), "type": string(t.Type), "action": string(t.Action)})
		}
		m["topicPolicy"] = map[string]any{"topics": topics}
	}
	if a.ContentPolicy != nil {
		var filters []any
		for _, f := range a.ContentPolicy.Filters {
			filters = append(filters, map[string]any{"type": string(f.Type), "confidence": string(f.Confidence), "filterStrength": string(f.FilterStrength), "action": string(f.Action)})
		}
		m["contentPolicy"] = map[string]any{"filters": filters}
	}
	if a.WordPolicy != nil {
		var custom, managed []any
		for _, w := range a.WordPolicy.CustomWords {
			custom = append(custom, map[string]any{"match": deref(w.Match), "action": string(w.Action)})
		}
		for _, w := range a.WordPolicy.ManagedWordLists {
			managed = append(managed, map[string]any{"match": deref(w.Match), "type": string(w.Type), "action": string(w.Action)})
		}
		m["wordPolicy"] = map[string]any{"customWords": custom, "managedWordLists": managed}
	}
	if a.SensitiveInformationPolicy != nil {
		var pii, regexes []any
		for _, p := range a.SensitiveInformationPolicy.PiiEntities {
			pii = append(pii, map[string]any{"match": deref(p.Match), "type": string(p.Type), "action": string(p.Action)})
		}
		for _, r := range a.SensitiveInformationPolicy.Regexes {
			regexes = append(regexes, map[string]any{"name": deref(r.Name), "match": deref(r.Match), "regex": deref(r.Regex), "action": string(r.Action)})
		}
		m["sensitiveInformationPolicy"] = map[string]any{"piiEntities": pii, "regexes": regexes}
	}
	if a.ContextualGroundingPolicy != nil {
		var filters []any
		for _, f := range a.ContextualGroundingPolicy.Filters {
			filters = append(filters, map[string]any{"type": string(f.Type), "threshold": derefFloat(f.Threshold), "score": derefFloat(f.Score), "action": string(f.Action)})
		}
		m["contextualGroundingPolicy"] = map[string]any{"filters": filters}
	}
	return m
}

// redactMatches replaces every "match" and "regex" value with "[REDACTED]", so what the user wrote
// is never echoed in an error or a log (LiteLLM's redact_nested_match_and_regex_keys). It changes v
// in place and returns it.
func redactMatches[T any](v T) T {
	var walk func(any)
	walk = func(node any) {
		switch n := node.(type) {
		case map[string]any:
			for _, k := range []string{"match", "regex"} {
				if _, ok := n[k]; ok {
					n[k] = "[REDACTED]"
				}
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(any(v))
	return v
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefFloat(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

func derefInt(i *int32) int32 {
	if i == nil {
		return 0
	}
	return *i
}
