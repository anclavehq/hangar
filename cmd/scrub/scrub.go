package scrub

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	scrubsvc "github.com/anclavehq/hangar/internal/service/scrub"
	"github.com/anclavehq/hangar/internal/storage"
)

// Command returns `hangar scrub`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "scrub", Short: "Verify chunk integrity offline"}, runCommand(rt))
}

func runCommand(rt *cmdutil.Runtime) *cobra.Command {
	var (
		configPath string
		opts       scrubsvc.Opts
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Re-hash every chunk, quarantine corrupt ones and report dangling references (server stopped)",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := config.OpenExisting(configPath); err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			defer func() {
				_ = database.Close() // read-mostly run: a close error leaves nothing to recover
			}()

			if _, err := storage.OpenChunkBackend(); err != nil {
				return fmt.Errorf("open chunk storage: %w", err)
			}

			opts.Context = cmd.Context()
			stats, err := scrubsvc.Run(opts)
			if err != nil {
				return fmt.Errorf("scrub failed: %w", err)
			}
			return rt.PrintObject(stats)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "report findings without quarantining corrupt chunks")
	cmd.Flags().Int64Var(&opts.RateBytesPerSec, "rate", 0, "maximum bytes per second to scan, 0 for unlimited")
	return cmd
}
