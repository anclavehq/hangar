package iam

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

func policyCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		policyCreateCommand(rt),
		policyUpdateCommand(rt),
		policyListCommand(rt),
		policyGetCommand(rt),
		policyDeleteCommand(rt),
	}
}

func policyCreateCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an identity policy from a JSON document (IAM policy language, no Principal)",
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

			created, err := c.CreateIAMPolicy(args[0], raw)
			if err != nil {
				return fmt.Errorf("create policy %s: %w", args[0], err)
			}
			return rt.PrintResult(created, "Created policy %q.", created.Name)
		},
	}
	cmdutil.FileFlag(cmd, &file, "policy")
	return cmd
}

func policyUpdateCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Replace the document of an identity policy; the change applies to the next request",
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

			updated, err := c.UpdateIAMPolicy(args[0], raw)
			if err != nil {
				return fmt.Errorf("update policy %s: %w", args[0], err)
			}
			return rt.PrintResult(updated, "Updated policy %q.", updated.Name)
		},
	}
	cmdutil.FileFlag(cmd, &file, "policy")
	return cmd
}

func policyListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List identity policies",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			policies, err := c.ListIAMPolicies()
			if err != nil {
				return fmt.Errorf("list policies: %w", err)
			}

			rows := make([][]string, 0, len(policies))
			for _, p := range policies {
				rows = append(rows, []string{p.Name, cmdutil.Timestamp(p.CreatedAt)})
			}
			return rt.PrintList(policies, []string{"name", "created"}, rows, "No policies.")
		},
	}
}

func policyGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <name>",
		Short: "Print the document of an identity policy",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			found, err := c.GetIAMPolicy(args[0])
			if err != nil {
				return fmt.Errorf("get policy %s: %w", args[0], err)
			}
			return rt.PrintDocument(found.Document)
		},
	}
}

func policyDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an identity policy; refused while a user or a group still carries it",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Delete policy %q?", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteIAMPolicy(args[0]); err != nil {
				return fmt.Errorf("delete policy %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"deleted": args[0]}, "Deleted policy %q.", args[0])
		},
	}
}
