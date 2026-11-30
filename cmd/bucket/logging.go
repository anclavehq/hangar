package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var loggingSetting = setting{
	name:  "logging",
	title: "access logging",
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketLogging(name)
	},
	del: (*client.Client).DeleteBucketLogging,
}

func loggingCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(loggingSetting, "Manage server access logging",
		settingGetCommand(rt, loggingSetting),
		loggingSetCommand(rt),
		settingDeleteCommand(rt, loggingSetting),
	)
}

func loggingSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var cfg bucket.LoggingConfig

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Write access logs of a bucket to a target bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketLogging(args[0], &cfg)
			if err != nil {
				return fmt.Errorf("set access logging of bucket %s: %w", args[0], err)
			}
			return rt.PrintObject(out)
		},
	}
	cmd.Flags().StringVar(&cfg.TargetBucket, "target-bucket", "", "bucket that receives the log objects")
	cmd.Flags().StringVar(&cfg.TargetPrefix, "target-prefix", "", "prefix of the log object keys")
	_ = cmd.MarkFlagRequired("target-bucket") // defined above, marking cannot fail
	return cmd
}
