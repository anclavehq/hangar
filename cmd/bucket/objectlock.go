package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var objectLockSetting = setting{
	name:  "object-lock",
	title: "object lock configuration",
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketObjectLock(name)
	},
}

func objectLockCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(objectLockSetting, "Manage object lock (WORM retention); it cannot be turned off once enabled",
		settingGetCommand(rt, objectLockSetting),
		objectLockSetCommand(rt, "set"),
		cmdutil.Deprecate(rt, objectLockSetCommand(rt, "enable"), "hangar bucket object-lock set"),
	)
}

func objectLockSetCommand(rt *cmdutil.Runtime, verb string) *cobra.Command {
	var (
		mode  string
		days  int
		years int
	)

	cmd := &cobra.Command{
		Use:   verb + " <bucket>",
		Short: "Enable object lock on a versioned bucket, with an optional default retention",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if mode == "" && (days > 0 || years > 0) {
				return cmdutil.NewUsageError(cmd, "--default-days and --default-years need --default-mode GOVERNANCE or COMPLIANCE")
			}

			cfg := &bucket.ObjectLockConfig{Enabled: true}
			if mode != "" {
				cfg.DefaultRetention = &bucket.DefaultRetention{Mode: mode, Days: days, Years: years}
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketObjectLock(args[0], cfg)
			if err != nil {
				return fmt.Errorf("set object lock of bucket %s: %w", args[0], err)
			}
			return rt.PrintObject(out)
		},
	}
	cmd.Flags().StringVar(&mode, "default-mode", "", "default retention mode: GOVERNANCE or COMPLIANCE")
	cmd.Flags().IntVar(&days, "default-days", 0, "default retention in days")
	cmd.Flags().IntVar(&years, "default-years", 0, "default retention in years")
	cmd.MarkFlagsMutuallyExclusive("default-days", "default-years")
	return cmd
}
