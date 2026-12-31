package pyregex

import (
	"strings"
	"testing"
)

// The depths are those at which LiteLLM still sends the pattern of a tool of a Chat Completions call
// to Azure, and drops it.
func TestNesting(t *testing.T) {
	nested := func(open, end string) func(int) string {
		return func(n int) string { return strings.Repeat(open, n) + "a" + strings.Repeat(end, n) }
	}
	for name, tc := range map[string]struct {
		pattern func(int) string
		deepest int
	}{
		"groups":       {nested("(", ")"), 486},
		"not captured": {nested("(?:", ")"), 486},
		"lookaheads":   {nested("(?=", ")"), 486},
		"alternatives": {nested("(a|", ")"), 486},
		"repeated":     {nested("(?:", ")*"), 486},
		"conditionals": {func(n int) string { return "(a)" + nested("(?(1)", ")")(n) }, 973},
	} {
		t.Run(name, func(t *testing.T) {
			if !Compiles(tc.pattern(tc.deepest)) {
				t.Errorf("%d nested: refused", tc.deepest)
			}
			if Compiles(tc.pattern(tc.deepest + 1)) {
				t.Errorf("%d nested: compiled", tc.deepest+1)
			}
		})
	}
	t.Run("one after the other", func(t *testing.T) {
		if !Compiles(strings.Repeat("(?:a)", 5000)) {
			t.Error("groups that are not nested count as nested")
		}
	})
}

// The stack must not overflow: no recover catches that.
func TestEndlessBrackets(t *testing.T) {
	for _, open := range []string{"(", "(?:", "(?=", "(?<=", "(a|"} {
		if Compiles(strings.Repeat(open, 10_000_000/len(open))) {
			t.Errorf("%q repeated compiled", open)
		}
	}
	if Compiles("(a)" + strings.Repeat("(?(1)", 2_000_000)) {
		t.Error("conditionals compiled")
	}
}
