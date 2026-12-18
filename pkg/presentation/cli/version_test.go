package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/shared/version"
)

// `meteor-llm version` and `--version` print the build's version, commit and date.
func TestVersion(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}} {
		root := NewRootCommand()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		want := "meteor-llm " + version.Version + " (commit " + version.Commit + ", built " + version.Date + ")\n"
		if out.String() != want {
			t.Errorf("%v printed %q, want %q", args, out.String(), want)
		}
	}
}

func TestVersionIsSemver(t *testing.T) {
	if strings.HasPrefix(version.Version, "v") || strings.Count(version.Version, ".") < 2 {
		t.Errorf("Version %q is not X.Y.Z without a leading v", version.Version)
	}
}
