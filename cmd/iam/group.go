package iam

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	svc "github.com/anclavehq/hangar/internal/service/iam"
)

func groupCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		groupCreateCommand(rt),
		groupListCommand(rt),
		groupGetCommand(rt),
		groupDeleteCommand(rt),
		groupChangeCommand(rt, "add-member", "<group> <user>", "Add a user to a group", (*client.Client).AddIAMGroupMember),
		groupChangeCommand(rt, "remove-member", "<group> <user>", "Remove a user from a group", (*client.Client).RemoveIAMGroupMember),
		groupChangeCommand(rt, "attach-policy", "<group> <policy>", "Attach a policy to a group: every member gets it", (*client.Client).AttachIAMGroupPolicy),
		groupChangeCommand(rt, "detach-policy", "<group> <policy>", "Detach a policy from a group", (*client.Client).DetachIAMGroupPolicy),
	}
}

func groupCreateCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "create <name>",
		Short: "Create an empty group",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			group, err := c.CreateIAMGroup(args[0])
			if err != nil {
				return fmt.Errorf("create group %s: %w", args[0], err)
			}
			return printGroup(rt, group)
		},
	}
}

func groupListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List groups",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			groups, err := c.ListIAMGroups()
			if err != nil {
				return fmt.Errorf("list groups: %w", err)
			}

			rows := make([][]string, 0, len(groups))
			for _, g := range groups {
				rows = append(rows, []string{g.Name, cmdutil.List(g.Members, ""), cmdutil.List(g.Policies, ""), cmdutil.Timestamp(g.CreatedAt)})
			}
			return rt.PrintList(groups, []string{"name", "members", "policies", "created"}, rows, "No groups.")
		},
	}
}

func groupGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <name>",
		Short: "Show a group with its members and attached policies",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			group, err := c.GetIAMGroup(args[0])
			if err != nil {
				return fmt.Errorf("get group %s: %w", args[0], err)
			}
			return printGroup(rt, group)
		},
	}
}

func groupDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a group: its members lose the policies it carried",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Delete group %q? Its members lose the policies it carried.", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteIAMGroup(args[0]); err != nil {
				return fmt.Errorf("delete group %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"deleted": args[0]}, "Deleted group %q.", args[0])
		},
	}
}

func groupChangeCommand(rt *cmdutil.Runtime, verb, placeholders, short string, call func(*client.Client, string, string) (*svc.Group, error)) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " " + placeholders,
		Short: short,
		Args:  cmdutil.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			group, err := call(c, args[0], args[1])
			if err != nil {
				return fmt.Errorf("%s %s of group %s: %w", verb, args[1], args[0], err)
			}
			return printGroup(rt, group)
		},
	}
}

func printGroup(rt *cmdutil.Runtime, g *svc.Group) error {
	return rt.PrintFields(g,
		cmdutil.Field{Name: "Name", Value: g.Name},
		cmdutil.Field{Name: "Members", Value: cmdutil.List(g.Members, "")},
		cmdutil.Field{Name: "Policies", Value: cmdutil.List(g.Policies, "")},
		cmdutil.Field{Name: "Created", Value: cmdutil.Timestamp(g.CreatedAt)},
	)
}
