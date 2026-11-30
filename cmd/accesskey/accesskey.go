package accesskey

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
)

const permissionsHelp = "permission: read, write, delete, admin or replication; repeat or separate with commas"

// Command returns `hangar access-key`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "access-key", Short: "Manage the S3 access keys clients sign requests with"}, commands(rt)...)
}

// LegacyCommand is the deprecated `hangar s3keys` tree.
func LegacyCommand(rt *cmdutil.Runtime) *cobra.Command {
	cmd := cmdutil.Group(&cobra.Command{Use: "s3keys", Short: "Manage S3 access keys"},
		listCommand(rt),
		createCommand(rt),
		getCommand(rt),
		legacyUpdateCommand(rt),
		deleteCommand(rt),
	)
	return cmdutil.Deprecate(rt, cmd, "hangar access-key")
}

func commands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		listCommand(rt),
		createCommand(rt),
		getCommand(rt),
		updateCommand(rt),
		deleteCommand(rt),
	}
}

func listCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List access keys; secrets are never shown again after creation",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			result, err := c.ListS3Keys()
			if err != nil {
				return fmt.Errorf("list access keys: %w", err)
			}

			rows := make([][]string, 0, len(result.Keys))
			for _, k := range result.Keys {
				rows = append(rows, []string{k.AccessKeyID, cmdutil.List(k.Permissions, ""), bucketScope(k), cmdutil.Timestamp(k.CreatedAt)})
			}
			return rt.PrintList(result.Keys, []string{"access key id", "permissions", "buckets", "created"}, rows, "No access keys.")
		},
	}
}

func createCommand(rt *cmdutil.Runtime) *cobra.Command {
	var req client.CreateS3KeyRequest

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an access key and print its secret once",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			key, err := c.CreateS3Key(&req)
			if err != nil {
				return fmt.Errorf("create access key: %w", err)
			}

			if err := rt.PrintFields(key, append(keyFields(*key), cmdutil.Field{Name: "Secret key", Value: key.SecretKey})...); err != nil {
				return err
			}
			if !rt.JSON() {
				rt.Notice("Store the secret key now: Hangar cannot show it again.")
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVarP(&req.Permissions, "perm", "p", nil, permissionsHelp)
	cmd.Flags().StringSliceVarP(&req.Buckets, "bucket", "b", nil, "restrict the key to this bucket; repeat for several (default: all buckets)")
	_ = cmd.MarkFlagRequired("perm") // defined above, marking cannot fail
	return cmd
}

func getCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <access-key-id>",
		Short: "Show an access key",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			key, err := c.GetS3Key(args[0])
			if err != nil {
				return fmt.Errorf("get access key %s: %w", args[0], err)
			}
			return rt.PrintFields(key, keyFields(*key)...)
		},
	}
}

func updateCommand(rt *cmdutil.Runtime) *cobra.Command {
	var (
		permissions []string
		buckets     []string
		allBuckets  bool
	)

	cmd := &cobra.Command{
		Use:   "update <access-key-id>",
		Short: "Change the permissions or bucket scope of an access key; what you do not pass is kept",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if !flags.Changed("perm") && !flags.Changed("bucket") && !allBuckets {
				return cmdutil.NewUsageError(cmd, "nothing to change: pass --perm, --bucket or --all-buckets")
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			current, err := c.GetS3Key(args[0])
			if err != nil {
				return fmt.Errorf("get access key %s: %w", args[0], err)
			}

			if current.BucketsRevoked && !flags.Changed("bucket") && !allBuckets {
				return cmdutil.NewUsageError(cmd, "the bucket scope of %s was revoked: pass --bucket or --all-buckets to set a new one", args[0])
			}

			req := client.UpdateS3KeyRequest{Permissions: current.Permissions, Buckets: current.Buckets}
			if flags.Changed("perm") {
				req.Permissions = permissions
			}
			if flags.Changed("bucket") {
				req.Buckets = buckets
			}
			if allBuckets {
				req.Buckets = []string{}
			}

			key, err := c.UpdateS3Key(args[0], &req)
			if err != nil {
				return fmt.Errorf("update access key %s: %w", args[0], err)
			}
			return rt.PrintFields(key, keyFields(*key)...)
		},
	}
	cmd.Flags().StringSliceVarP(&permissions, "perm", "p", nil, permissionsHelp+"; replaces the current permissions")
	cmd.Flags().StringSliceVarP(&buckets, "bucket", "b", nil, "restrict the key to this bucket; repeat for several; replaces the current scope")
	cmd.Flags().BoolVar(&allBuckets, "all-buckets", false, "let the key reach every bucket")
	cmd.MarkFlagsMutuallyExclusive("bucket", "all-buckets")
	return cmd
}

// legacyUpdateCommand keeps the replace semantics of `s3keys update`: no --bucket means all buckets.
func legacyUpdateCommand(rt *cmdutil.Runtime) *cobra.Command {
	var req client.UpdateS3KeyRequest

	cmd := &cobra.Command{
		Use:   "update <access-key-id>",
		Short: "Replace the permissions and bucket scope of an access key",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if req.Buckets == nil {
				req.Buckets = []string{}
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			key, err := c.UpdateS3Key(args[0], &req)
			if err != nil {
				return fmt.Errorf("update access key %s: %w", args[0], err)
			}
			return rt.PrintFields(key, keyFields(*key)...)
		},
	}
	cmd.Flags().StringSliceVarP(&req.Permissions, "perm", "p", nil, permissionsHelp)
	cmd.Flags().StringSliceVarP(&req.Buckets, "bucket", "b", nil, "restrict the key to this bucket; repeat for several (default: all buckets)")
	_ = cmd.MarkFlagRequired("perm") // defined above, marking cannot fail
	return cmd
}

func deleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <access-key-id>",
		Short: "Delete an access key: clients using it are refused at once",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Delete access key %q? Clients using it stop working.", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteS3Key(args[0]); err != nil {
				return fmt.Errorf("delete access key %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"deleted": args[0]}, "Deleted access key %q.", args[0])
		},
	}
}

func keyFields(k client.S3KeyResponse) []cmdutil.Field {
	return []cmdutil.Field{
		{Name: "Access key id", Value: k.AccessKeyID},
		{Name: "Permissions", Value: cmdutil.List(k.Permissions, "")},
		{Name: "Buckets", Value: bucketScope(k)},
		{Name: "Created", Value: cmdutil.Timestamp(k.CreatedAt)},
	}
}

func bucketScope(k client.S3KeyResponse) string {
	if k.BucketsRevoked {
		return "none (revoked)"
	}
	return cmdutil.List(k.Buckets, "all")
}
