package storage

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar storage`, the drives that hold the chunks of this node.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "storage", Short: "Inspect the drives that hold the chunks and heal a drive set"},
		statusCommand(rt),
		cmdutil.Group(&cobra.Command{Use: "drive", Short: "Replace a failed drive of a drive set"},
			driveReplaceCommand(rt),
		),
		cmdutil.Group(&cobra.Command{Use: "heal", Short: "Rebuild missing shards of a drive set"},
			healStartCommand(rt),
			healStatusCommand(rt),
		),
	)
}

func statusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the storage layout, the state and free space of every drive, the metadata copies and the heal progress",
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

func driveReplaceCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "replace <path>",
		Short: "Format the empty directory of a missing drive as its replacement and rebuild its shards there",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := args[0]
			if err := rt.Confirm(fmt.Sprintf("Format %s as the replacement of its missing drive and rebuild its shards there?", path)); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			drive, err := c.ReplaceStorageDrive(path)
			if err != nil {
				return fmt.Errorf("replace drive %s: %w", path, err)
			}
			if !rt.JSON() {
				rt.Notice("Drive %d at %s is being refilled; follow it with `hangar storage heal status`.", drive.Index, drive.Path)
			}
			return rt.PrintObject(drive)
		},
	}
}
