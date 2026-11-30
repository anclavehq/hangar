package storage

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sowahq/hangar/cmd/cmdutil"
)

// Command returns `hangar storage`, the drives that hold the chunks of this node.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "storage", Short: "Inspect the drives that hold the chunks and heal a drive set"},
		statusCommand(rt),
		cmdutil.Group(&cobra.Command{Use: "heal", Short: "Rebuild missing shards of a drive set"},
			healStartCommand(rt),
			healStatusCommand(rt),
		),
	)
}

func statusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the storage layout, the state and free space of every drive, and the heal progress",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			report, err := c.GetStorage()
			if err != nil {
				return fmt.Errorf("get storage status: %w", err)
			}
			return rt.PrintObject(report)
		},
	}
}

func healStartCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Probe offline drives and start a full heal pass in the background",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.StartStorageHeal()
			if err != nil {
				return fmt.Errorf("start heal: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
}

func healStatusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the progress of the healer",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			status, err := c.GetStorageHeal()
			if err != nil {
				return fmt.Errorf("get heal status: %w", err)
			}
			return rt.PrintObject(status)
		},
	}
}
