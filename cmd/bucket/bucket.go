package bucket

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

// Command returns `hangar bucket` and its subcommands; legacy are hidden deprecated aliases.
func Command(rt *cmdutil.Runtime, legacy ...*cobra.Command) *cobra.Command {
	cmd := cmdutil.Group(&cobra.Command{
		Use:   "bucket",
		Short: "Create, inspect and configure buckets",
	},
		listCommand(rt),
		createCommand(rt),
		getCommand(rt),
		deleteCommand(rt),
		encryptionCommand(rt),
		policyCommand(rt),
		publicAccessBlockCommand(rt),
		objectLockCommand(rt),
		websiteCommand(rt),
		loggingCommand(rt),
		taggingCommand(rt),
		corsCommand(rt),
		lifecycleCommand(rt),
		quotaCommand(rt),
		versioningCommand(rt),
		publicCommand(rt),
	)
	cmd.AddCommand(legacy...)
	return cmd
}

func listCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List buckets",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			result, err := c.ListBuckets()
			if err != nil {
				return fmt.Errorf("list buckets: %w", err)
			}

			rows := make([][]string, 0, len(result.Buckets))
			for _, b := range result.Buckets {
				rows = append(rows, []string{b.Name, cmdutil.YesNo(b.Public), versioningState(b), cmdutil.YesNo(b.ObjectLockEnabled), quotaSummary(b), cmdutil.Timestamp(b.CreatedAt)})
			}
			return rt.PrintList(result.Buckets, []string{"name", "public", "versioning", "object lock", "quota", "created"}, rows, "No buckets.")
		},
	}
}

func createCommand(rt *cmdutil.Runtime) *cobra.Command {
	var public bool

	cmd := &cobra.Command{
		Use:   "create <bucket>",
		Short: "Create a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			created, err := c.CreateBucket(&bucket.CreateBucketRequest{Name: args[0], Public: public})
			if err != nil {
				return fmt.Errorf("create bucket %s: %w", args[0], err)
			}
			return rt.PrintFields(created.BucketInfo, bucketFields(*created.BucketInfo, nil)...)
		},
	}
	cmd.Flags().BoolVar(&public, "public", false, "allow anonymous reads of the bucket's objects")
	return cmd
}

func getCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show a bucket, its settings and its usage",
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
			return rt.PrintFields(details, bucketFields(details.BucketInfo, details.Usage)...)
		},
	}
}

func deleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete <bucket>",
		Short: "Delete a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			c, err := rt.Client()
			if err != nil {
				return err
			}

			details, err := c.GetBucket(name)
			if err != nil {
				return fmt.Errorf("get bucket %s: %w", name, err)
			}

			if err := rt.Confirm(deleteQuestion(name, force, details.Usage)); err != nil {
				return err
			}

			if err := c.DeleteBucket(name, force); err != nil {
				return fmt.Errorf("delete bucket %s: %w", name, err)
			}
			return rt.PrintResult(map[string]string{"deleted": name}, "Deleted bucket %q.", name)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "also delete every object the bucket holds")
	return cmd
}

func deleteQuestion(name string, force bool, usage *client.BucketUsage) string {
	if !force {
		return fmt.Sprintf("Delete bucket %q?", name)
	}
	if usage == nil {
		return fmt.Sprintf("Delete bucket %q and all its objects?", name)
	}
	return fmt.Sprintf("Delete bucket %q and its %d objects?", name, usage.Objects)
}

func bucketFields(b bucket.BucketInfo, usage *client.BucketUsage) []cmdutil.Field {
	fields := []cmdutil.Field{
		{Name: "Name", Value: b.Name},
		{Name: "Created", Value: cmdutil.Timestamp(b.CreatedAt)},
		{Name: "Public", Value: cmdutil.YesNo(b.Public)},
		{Name: "Versioning", Value: versioningState(b)},
		{Name: "Object lock", Value: cmdutil.YesNo(b.ObjectLockEnabled)},
		{Name: "Quota", Value: quotaSummary(b)},
		{Name: "Policy", Value: cmdutil.YesNo(b.HasPolicy)},
		{Name: "Replication", Value: cmdutil.YesNo(b.HasReplication)},
	}

	if usage != nil {
		fields = append(fields,
			cmdutil.Field{Name: "Objects", Value: strconv.FormatInt(usage.Objects, 10)},
			cmdutil.Field{Name: "Size", Value: cmdutil.Bytes(usage.Bytes)},
		)
	}
	return fields
}

func versioningState(b bucket.BucketInfo) string {
	switch {
	case b.VersioningEnabled:
		return "enabled"
	case b.VersioningConfigured:
		return "suspended"
	default:
		return "off"
	}
}

func quotaSummary(b bucket.BucketInfo) string {
	if b.MaxBytes == 0 && b.MaxObjects == 0 {
		return "none"
	}

	bytes, objects := "unlimited", "unlimited"
	if b.MaxBytes > 0 {
		bytes = cmdutil.Bytes(b.MaxBytes)
	}
	if b.MaxObjects > 0 {
		objects = strconv.FormatInt(b.MaxObjects, 10) + " objects"
	}
	return bytes + ", " + objects
}
