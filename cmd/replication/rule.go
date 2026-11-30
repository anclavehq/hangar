package replication

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func ruleCommand(rt *cmdutil.Runtime, use string) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: use, Short: "Manage the replication rules of a bucket"},
		ruleGetCommand(rt),
		ruleSetCommand(rt),
		ruleDeleteCommand(rt),
	)
}

func ruleGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Print the replication rules of a bucket as JSON",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			cfg, err := c.GetBucketReplication(args[0])
			if err != nil {
				return fmt.Errorf("get replication rules of bucket %s: %w", args[0], err)
			}
			return cmdutil.WriteJSON(rt.Out, cfg)
		},
	}
}

func ruleSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: `Set the replication rules of a bucket from a JSON document {"rules":[...]}`,
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := cmdutil.ReadDocument(rt, file)
			if err != nil {
				return err
			}

			var cfg bucket.ReplicationConfiguration
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return fmt.Errorf("parse JSON document: %w", err)
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketReplication(args[0], cfg)
			if err != nil {
				return fmt.Errorf("set replication rules of bucket %s: %w", args[0], err)
			}
			return cmdutil.WriteJSON(rt.Out, out)
		},
	}
	cmdutil.FileFlag(cmd, &file, "replication configuration")
	return cmd
}

func ruleDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bucket>",
		Short: "Remove the replication rules of a bucket and stop replicating it",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Remove the replication rules of bucket %q and stop replicating it?", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteBucketReplication(args[0]); err != nil {
				return fmt.Errorf("remove replication rules of bucket %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"bucket": args[0], "deleted": "replication"}, "Removed the replication rules of bucket %q.", args[0])
		},
	}
}
