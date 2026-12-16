package cli

import (
	"errors"

	"github.com/spf13/cobra"
)

func newProxyCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "Serve the LLM proxy (OpenAI Responses API and Anthropic Messages API)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return errors.New("not implemented yet")
		},
	}
	o.addFlags(cmd)
	return cmd
}
