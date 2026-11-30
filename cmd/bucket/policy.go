package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
)

var policySetting = setting{
	name:  "policy",
	title: "bucket policy",
	del:   (*client.Client).DeleteBucketPolicy,
}

func policyCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(policySetting, "Manage the bucket policy (IAM-style JSON)",
		policyGetCommand(rt),
		policySetCommand(rt),
		settingDeleteCommand(rt, policySetting),
	)
}

func policyGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Print the policy document of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			raw, err := c.GetBucketPolicy(args[0])
			if err != nil {
				return fmt.Errorf("get policy of bucket %s: %w", args[0], err)
			}
			return rt.PrintDocument(raw)
		},
	}
}

func policySetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Set the policy of a bucket from a JSON document",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := cmdutil.ReadDocument(rt, file)
			if err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.PutBucketPolicy(args[0], raw); err != nil {
				return fmt.Errorf("set policy of bucket %s: %w", args[0], err)
			}

			if rt.JSON() {
				return rt.PrintDocument(raw)
			}
			return rt.PrintResult(nil, "Set the policy of bucket %q.", args[0])
		},
	}
	cmdutil.FileFlag(cmd, &file, "policy")
	return cmd
}
