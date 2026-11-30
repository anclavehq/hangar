package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

type quotaView struct {
	Bucket     string `json:"bucket"`
	MaxBytes   int64  `json:"max_bytes"`
	MaxObjects int64  `json:"max_objects"`
}

func quotaCommand(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "quota", Short: "Manage the size and object count limits of a bucket"},
		quotaGetCommand(rt),
		quotaSetCommand(rt),
		quotaDeleteCommand(rt),
	)
}

func quotaGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show the quota of a bucket (0 means unlimited)",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			details, err := c.GetBucket(args[0])
			if err != nil {
				return fmt.Errorf("get bucket %s: %w", args[0], err)
			}
			return printQuota(rt, details.BucketInfo)
		},
	}
}

func quotaSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var maxBytes, maxObjects int64

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Change the quota of a bucket; a limit you do not pass keeps its current value",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("max-bytes") && !cmd.Flags().Changed("max-objects") {
				return cmdutil.NewUsageError(cmd, "nothing to change: pass --max-bytes, --max-objects or both")
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			details, err := c.GetBucket(args[0])
			if err != nil {
				return fmt.Errorf("get bucket %s: %w", args[0], err)
			}
			if !cmd.Flags().Changed("max-bytes") {
				maxBytes = details.MaxBytes
			}
			if !cmd.Flags().Changed("max-objects") {
				maxObjects = details.MaxObjects
			}

			out, err := c.UpdateBucketQuota(args[0], maxBytes, maxObjects)
			if err != nil {
				return fmt.Errorf("set quota of bucket %s: %w", args[0], err)
			}
			return printQuota(rt, *out)
		},
	}
	cmd.Flags().Int64Var(&maxBytes, "max-bytes", 0, "maximum total size in bytes, 0 for unlimited")
	cmd.Flags().Int64Var(&maxObjects, "max-objects", 0, "maximum number of objects, 0 for unlimited")
	return cmd
}

func quotaDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bucket>",
		Short: "Remove both limits of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Remove the quota of bucket %q?", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if _, err := c.UpdateBucketQuota(args[0], 0, 0); err != nil {
				return fmt.Errorf("remove quota of bucket %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"bucket": args[0], "deleted": "quota"}, "Removed the quota of bucket %q.", args[0])
		},
	}
}

func printQuota(rt *cmdutil.Runtime, b bucket.BucketInfo) error {
	view := quotaView{Bucket: b.Name, MaxBytes: b.MaxBytes, MaxObjects: b.MaxObjects}
	return rt.PrintFields(view,
		cmdutil.Field{Name: "Bucket", Value: b.Name},
		cmdutil.Field{Name: "Max size", Value: limit(b.MaxBytes, cmdutil.Bytes)},
		cmdutil.Field{Name: "Max objects", Value: limit(b.MaxObjects, func(n int64) string { return fmt.Sprint(n) })},
	)
}

func limit(n int64, format func(int64) string) string {
	if n == 0 {
		return "unlimited"
	}
	return format(n)
}
