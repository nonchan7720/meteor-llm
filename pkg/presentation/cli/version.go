package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/shared/version"
)

// versionLine is what `meteor-llm version` and `meteor-llm --version` print.
func versionLine() string {
	return fmt.Sprintf("meteor-llm %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			cmd.Print(versionLine())
		},
	}
}
