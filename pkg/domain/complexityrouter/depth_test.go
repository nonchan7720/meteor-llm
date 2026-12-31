package complexityrouter

import (
	"strings"
	"testing"
)

// The stack must not overflow: no recover catches that.
func TestDeeplyNestedJSON(t *testing.T) {
	for _, open := range []string{"[", `{"a":`} {
		if _, err := decodeOrdered([]byte(strings.Repeat(open, 5_000_000))); err == nil {
			t.Errorf("%q repeated was read", open)
		}
	}
}
