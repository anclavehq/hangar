package replication

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar replication`: remote targets, rules, resync and status.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "replication", Short: "Replicate buckets to remote S3 targets"},
		targetCommand(rt, "target"),
		ruleCommand(rt, "rule"),
		resyncCommand(rt),
		statusCommand(rt),
	)
}

// LegacyBucketCommands are the deprecated `hangar bucket remote` and `hangar bucket replication` trees.
func LegacyBucketCommands(rt *cmdutil.Runtime) []*cobra.Command {
	remote := targetCommand(rt, "remote")
	for _, child := range remote.Commands() {
		if child.Name() == "delete" {
			child.Use = "remove <bucket> <target-id>"
		}
	}

	rules := ruleCommand(rt, "replication")
	rules.AddCommand(resyncCommand(rt), statusCommand(rt))

	return []*cobra.Command{
		cmdutil.Deprecate(rt, remote, "hangar replication target"),
		cmdutil.Deprecate(rt, rules, "hangar replication"),
	}
}

func resyncCommand(rt *cmdutil.Runtime) *cobra.Command {
	var target string

	cmd := &cobra.Command{
		Use:   "resync <bucket>",
		Short: "Send again every version that is missing or different on the targets",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.ResyncBucketReplication(args[0], target); err != nil {
				return fmt.Errorf("start resync of bucket %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"bucket": args[0], "target": target, "resync": "started"}, "Started a resync of bucket %q.", args[0])
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "target ARN to resync (default: every target of the bucket)")
	return cmd
}

func statusCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status [bucket]",
		Short: "Show replication progress per target, for one bucket or all",
		Args:  cmdutil.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucketName := ""
			if len(args) == 1 {
				bucketName = args[0]
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			targets, err := c.ReplicationStatus(bucketName)
			if err != nil {
				return fmt.Errorf("get replication status: %w", err)
			}

			rows := make([][]string, 0, len(targets))
			for _, t := range targets {
				rows = append(rows, []string{
					t.Bucket, t.Target,
					strconv.FormatUint(t.Backlog, 10),
					strconv.FormatUint(t.Completed, 10),
					strconv.FormatUint(t.Failed, 10),
					cmdutil.Bytes(int64(t.BytesSent)),
					t.LastError,
				})
			}
			return rt.PrintList(targets, []string{"bucket", "target", "backlog", "completed", "failed", "sent", "last error"}, rows, "No replication targets.")
		},
	}
}
