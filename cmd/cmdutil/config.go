package cmdutil

import "github.com/spf13/cobra"

// DefaultConfigPath is where local commands look for the optional configuration file.
const DefaultConfigPath = "config.toml"

// ConfigFlag adds the --config/-c flag of the commands that read the configuration locally.
func ConfigFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVarP(target, "config", "c", DefaultConfigPath, "path to the optional configuration file")
}
