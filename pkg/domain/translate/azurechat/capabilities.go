package azurechat

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
)

// Model capabilities. LiteLLM answers each capability question from its cost map; the answers for
// every Azure and OpenAI chat model name in the pinned image are snapshotted in capabilities_gen.go
// by testdata/gen/gen.py (an Azure deployment is often named after its model). A deployment name
// with no row of its own gets the row of a name the map does not know (cmProbe).

// cmFlag is a set of capability bits (the cap* constants in capabilities_gen.go).
type cmFlag uint64

// cmRow is LiteLLM's answer for one deployment name: the capability bits, an index into
// cmEffortLists and the reasoning efforts its cost-map row declares.
type cmRow struct {
	flags    cmFlag
	efforts  int
	declared []string
}

// cmLookup returns the capability row of a deployment name.
func cmLookup(model string) cmRow {
	if row, ok := cmRows[model]; ok {
		return row
	}
	return cmRows[cmProbe]
}

// has reports whether the deployment name has the capability.
func has(model string, flag cmFlag) bool {
	return cmLookup(model).flags&flag != 0
}

// breakpointSupport is deployment_prompt_cache_breakpoint_support: whether the deployment reads
// prompt_cache_breakpoint by its model_info, else its base model, else its own name; nil for none of
// them saying it.
func breakpointSupport(deployment string, opts Options) *bool {
	if opts.CacheBreakpoints != nil {
		return opts.CacheBreakpoints
	}
	for _, model := range []string{opts.BaseModel, deployment} {
		if model == "" {
			continue
		}
		row, listed := cmRows[model]
		var known *bool
		switch {
		case row.flags&capCacheBreakpoints != 0:
			known = new(true)
		case row.flags&capNoCacheBreakpoints != 0:
			known = new(false)
		case !listed:
			known = chatparams.NamedBreakpointSupport(model)
		}
		if known != nil {
			return known
		}
	}
	return nil
}

// efforts are the reasoning effort levels, in the order of the per-level capability bits.
var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// effortFlag is the capability bit of the named level among the per-level bits that start at first
// (capG5SupportsNone, capG5RefusesNone or capODisabledNone), and false for a level that is none of
// efforts.
func effortFlag(first cmFlag, level string) (cmFlag, bool) {
	for i, e := range efforts {
		if e == level {
			// three bits per level: supports, refuses, disabled
			return first << (3 * i), true
		}
	}
	return 0, false
}

// g5SupportsEffort is AzureOpenAIGPT5Config._supports_reasoning_effort_level.
func g5SupportsEffort(model, level string) bool {
	flag, ok := effortFlag(capG5SupportsNone, level)
	return ok && has(model, flag)
}

// g5RefusesEffort is AzureOpenAIGPT5Config.refuses_reasoning_effort_level: for a level that is no
// known level, the declared levels answer when the row has them, else it is refused only as an
// explicitly disabled one would be (never).
func g5RefusesEffort(model, level string) bool {
	if flag, ok := effortFlag(capG5RefusesNone, level); ok {
		return has(model, flag)
	}
	row := cmLookup(model)
	if row.flags&capG5DeclaresEfforts != 0 {
		return !slices.Contains(row.declared, level)
	}
	return false
}

// oDisablesEffort is is_explicitly_disabled_factory(model, None, "supports_<level>_reasoning_effort").
func oDisablesEffort(model, level string) bool {
	flag, ok := effortFlag(capODisabledNone, level)
	return ok && has(model, flag)
}

// MessagesEffort is normalize_reasoning_effort_value for the /v1/messages adapter on the Azure
// deployment: an effort the deployment does not accept is lowered to the nearest one it does.
func MessagesEffort(deployment, effort string) string {
	row := cmLookup(deployment)
	for i, lowered := range cmLowered {
		if lowered == effort {
			return cmEffortLists[row.efforts][i]
		}
	}
	return effort
}
