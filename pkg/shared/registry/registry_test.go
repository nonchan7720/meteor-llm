package registry_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/shared/registry"
)

func TestRegistry(t *testing.T) {
	t.Parallel()
	r := registry.New[func() int]("widget")
	r.Register(func() int { return 1 }, "b", "a")
	r.Register(func() int { return 2 }, "c")
	if got := r.Names(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("names %v", got)
	}
	f, err := r.Lookup("a")
	if err != nil || f() != 1 {
		t.Errorf("lookup a: %v", err)
	}
	if _, err := r.Lookup("z"); err == nil || !strings.Contains(err.Error(), `unsupported widget "z" (supported: [a b c])`) {
		t.Errorf("err = %v", err)
	}
}
