package openaichat

import "slices"

// Model capabilities. LiteLLM answers each capability question from its cost map and the OpenAI
// catalog (litellm.open_ai_chat_completion_models); the answers for every OpenAI chat model name in
// the pinned image are snapshotted in capabilities_gen.go by testdata/gen/gen.py. A model name with
// no row of its own gets the row of a name neither knows (cmProbe).

// cmFlag is a set of capability bits (the cap* constants in capabilities_gen.go).
type cmFlag uint64

// cmRow is LiteLLM's answer for one model name: the capability bits and the reasoning efforts its
// cost-map row declares.
type cmRow struct {
	flags    cmFlag
	declared []string
}

// cmLookup returns the capability row of a model name.
func cmLookup(model string) cmRow {
	if row, ok := cmRows[model]; ok {
		return row
	}
	return cmRows[cmProbe]
}

// has reports whether the model has the capability.
func has(model string, flag cmFlag) bool {
	return cmLookup(model).flags&flag != 0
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

// g5SupportsEffort is OpenAIGPT5Config._supports_reasoning_effort_level.
func g5SupportsEffort(model, level string) bool {
	flag, ok := effortFlag(capG5SupportsNone, level)
	return ok && has(model, flag)
}

// g5RefusesEffort is OpenAIGPT5Config.refuses_reasoning_effort_level: for a level that is no known
// level, the declared levels answer when the row has them, else it is refused only as an explicitly
// disabled one would be (never).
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
