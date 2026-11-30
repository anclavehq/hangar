package lifecycle

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar lifecycle`, the server-wide lifecycle sweep.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "lifecycle", Short: "Run the lifecycle sweep that applies every bucket's rules"},
		cmdutil.Group(&cobra.Command{Use: "run", Short: "Start or follow a lifecycle sweep"},
			StartCommand(rt, "start"),
			StatusCommand(rt),
		),
	)
}

// StartCommand starts a sweep; use names the command so the deprecated alias can reuse it.
func StartCommand(rt *cmdutil.Runtime, use string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: "Start a lifecycle sweep across all buckets in the background",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.StartLifecycleRun()
			if err != nil {
				return fmt.Errorf("start lifecycle run: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
}

func StatusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the state of the last lifecycle sweep",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.GetLifecycleRun()
			if err != nil {
				return fmt.Errorf("get lifecycle run status: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
}
