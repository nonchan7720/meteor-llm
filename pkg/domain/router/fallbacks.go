package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Target is where a fallback goes: a model group, and the request parameters the hop overrides.
type Target struct {
	// Group is the model group; empty for the group that failed (a target that only overrides
	// parameters).
	Group string
	// Params are the request parameters the hop overrides; they carry over to the later targets
	// of the chain.
	Params map[string]any
	// Tag is what the caller of the router keeps with the target (see EachTarget and Attempting).
	Tag any
}

// id is what makes two targets the same attempt: a group alone, or the target as written.
func (t Target) id() string {
	if len(t.Params) == 0 {
		return "group:" + t.Group
	}
	all := maps.Clone(t.Params)
	all["model"] = t.Group
	b, _ := json.Marshal(all) // maps marshal with sorted keys
	return "target:" + string(b)
}

// Generic is the key of the fallback chain of every group without its own.
const Generic = "*"

// FallbackList is a fallback list as LiteLLM writes one, in order: entries that key a group's chain
// ({"gpt": ["claude", {"model": "gpt-b", "temperature": 0}]}, "*" for every group), and bare group
// names, each the chain of every group. A request may instead give one chain for every group:
// group names, or targets that set request parameters ([{"model": "gpt-b", ...}]).
type FallbackList struct {
	entries []fallbackEntry
	// chain is a request's chain for every group (LiteLLM's client-side list).
	chain []Target
}

type fallbackEntry struct {
	// name is a bare group name; else key and its chain.
	name  string
	key   string
	chain []Target
}

// paramKeys are the keys that make a request's list of objects one chain of targets rather than
// keyed chains (LiteLLMParamsTypedDict's).
var paramKeys = []string{
	"model", "custom_llm_provider", "tpm", "rpm", "order", "weight", "max_parallel_requests",
	"api_key", "api_base", "api_version", "timeout", "stream_timeout", "max_retries", "organization",
	"drop_params", "region_name", "aws_access_key_id", "aws_secret_access_key", "aws_region_name",
}

// ParseFallbacks reads a fallback list as LiteLLM writes one (see FallbackList).
func ParseFallbacks(list []any) (FallbackList, error) {
	if chain, ok, err := clientSide(list); ok || err != nil {
		return FallbackList{chain: chain}, err
	}
	var out FallbackList
	for i, e := range list {
		switch v := e.(type) {
		case string:
			out.entries = append(out.entries, fallbackEntry{name: v})
		case map[string]any:
			// LiteLLM reads an entry's first key only; a Go map does not keep which was first
			if len(v) != 1 {
				return FallbackList{}, fmt.Errorf("fallback entry %d must map one model group to its fallbacks", i)
			}
			for key, targets := range v {
				chain, err := parseChain(targets)
				if err != nil {
					return FallbackList{}, fmt.Errorf("fallbacks of %q: %w", key, err)
				}
				out.entries = append(out.entries, fallbackEntry{key: key, chain: chain})
			}
		default:
			// LiteLLM skips an entry that is neither
		}
	}
	return out, nil
}

// EachTarget calls f with each target that overrides parameters, which f may change, up to its first error.
func (l FallbackList) EachTarget(f func(*Target) error) error {
	chains := [][]Target{l.chain}
	for _, e := range l.entries {
		chains = append(chains, e.chain)
	}
	for _, chain := range chains {
		for i := range chain {
			if len(chain[i].Params) == 0 {
				continue
			}
			if err := f(&chain[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// clientSide reads a list that is one chain for every group: all group names, or all targets with a
// parameter (LiteLLM's check_non_standard_fallback_format).
func clientSide(list []any) ([]Target, bool, error) {
	if len(list) == 0 {
		return nil, false, nil
	}
	names, targets := 0, 0
	param := false
	for _, e := range list {
		switch v := e.(type) {
		case string:
			names++
		case map[string]any:
			targets++
			for _, k := range paramKeys {
				if x, ok := v[k]; ok {
					if _, isList := x.([]any); !isList {
						param = true
					}
				}
			}
		}
	}
	if names != len(list) && (targets != len(list) || !param) {
		return nil, false, nil
	}
	chain, err := parseChain(list)
	return chain, true, err
}

// parseChain reads a chain: group names and targets.
func parseChain(v any) ([]Target, error) {
	switch x := v.(type) {
	case []any:
		var out []Target
		for _, t := range x {
			target, ok, err := parseTarget(t)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, target)
			}
		}
		return out, nil
	}
	// LiteLLM walks a string here as its characters, which no one means
	return nil, errors.New("expected a list of model groups")
}

// parseTarget reads one target; ok false for one LiteLLM skips.
func parseTarget(t any) (Target, bool, error) {
	switch v := t.(type) {
	case string:
		return Target{Group: v}, true, nil
	case map[string]any:
		group, isString := v["model"].(string)
		if m, ok := v["model"]; ok && !isString {
			return Target{}, false, fmt.Errorf("a fallback's model must be a model group, got %v", m)
		}
		var params map[string]any
		for k, x := range v {
			if k == "model" {
				continue
			}
			if params == nil {
				params = map[string]any{}
			}
			params[k] = x
		}
		return Target{Group: group, Params: params}, true, nil
	}
	return Target{}, false, nil
}

// Empty is whether the list has no entries.
func (l FallbackList) Empty() bool { return len(l.entries) == 0 && len(l.chain) == 0 }

// WithDefaults is the list with defaults appended as a "*" entry, as LiteLLM folds
// default_fallbacks into fallbacks: they replace a "*" entry the list has.
func (l FallbackList) WithDefaults(defaults []string) FallbackList {
	if len(defaults) == 0 || l.chain != nil {
		return l
	}
	chain := make([]Target, 0, len(defaults))
	for _, g := range defaults {
		chain = append(chain, Target{Group: g})
	}
	l.entries = append(slices.Clone(l.entries), fallbackEntry{key: Generic, chain: chain})
	return l
}

// Lookup is the chain of the first of groups that has its own, else the "*" chain
// (get_fallback_model_group_for_lookup_groups); ok false when there is none.
func (l FallbackList) Lookup(groups ...string) ([]Target, bool) {
	if l.chain != nil {
		return l.chain, true
	}
	var generic []Target
	found := false
	for _, g := range groups {
		chain, isGeneric, ok := l.lookupOne(g)
		if !ok {
			continue
		}
		if !isGeneric {
			return chain, true
		}
		if !found {
			generic, found = chain, true
		}
	}
	return generic, found
}

// lookupOne is get_fallback_model_group: the group's own entry, else the last bare name, else the
// last "*" entry.
func (l FallbackList) lookupOne(group string) (chain []Target, generic, ok bool) {
	var own, star []Target
	hasOwn, hasStar := false, false
	for _, e := range l.entries {
		switch {
		case e.name != "":
			own, hasOwn = []Target{{Group: e.name}}, true
		case e.key == group:
			return e.chain, false, true
		case e.key == Generic:
			star, hasStar = e.chain, true
		}
	}
	if hasOwn {
		return own, false, true
	}
	return star, true, hasStar
}

// keyed is whether an entry keys a non-empty chain for the group, or for every group
// (_has_fallback_group).
func (l FallbackList) keyed(group string) bool {
	keyedOnly := FallbackList{}
	for _, e := range l.entries {
		if e.name == "" {
			keyedOnly.entries = append(keyedOnly.entries, e)
		}
	}
	chain, _, ok := keyedOnly.lookupOne(group)
	return ok && len(chain) > 0
}
