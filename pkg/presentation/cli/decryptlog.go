package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
)

func newDecryptLogCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use:   "decrypt-log",
		Short: "Decrypt the texts of a log of the proxy, from standard input to standard output",
		Long: "Copy a log of the proxy from standard input to standard output with its encrypted values (enc:v1:...) decrypted. " +
			"The keys are LITELLM_SALT_KEY and the master keys of the config, or of LITELLM_MASTER_KEY without one: " +
			"to read a log written with an earlier key, set the variable to that key.",
		Example: "  meteor-llm decrypt-log --config config.yaml < proxy.log",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Parse(nil)
			if path := config.Path(o.configPath); path != "" {
				cfg, err = config.Load(path)
			}
			if err != nil {
				return err
			}
			opener, err := logseal.NewOpener(cfg.UnsealingKeys()...)
			if err != nil {
				return err
			}
			unopened, err := opener.Lines(cmd.OutOrStdout(), cmd.InOrStdin())
			if unopened > 0 {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%d values are left encrypted: none of the keys at hand encrypted them\n", unopened)
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&o.configPath, "config", "c", "", "config file (default $"+config.EnvConfigPath+")")
	return cmd
}
