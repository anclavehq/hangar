package iam

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	svc "github.com/anclavehq/hangar/internal/service/iam"
)

func userCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		userCreateCommand(rt),
		userListCommand(rt),
		userGetCommand(rt),
		userDeleteCommand(rt),
		userToggleCommand(rt, "enable", "Enable a user", true),
		userToggleCommand(rt, "disable", "Disable a user: its access keys are refused at once", false),
		userPolicyCommand(rt, "attach-policy", "Attach a policy to a user", (*client.Client).AttachIAMUserPolicy),
		userPolicyCommand(rt, "detach-policy", "Detach a policy from a user", (*client.Client).DetachIAMUserPolicy),
	}
}

func userCreateCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "create <name>",
		Short: "Create a user; it can do nothing until a policy is attached and an access key issued",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			user, err := c.CreateIAMUser(args[0])
			if err != nil {
				return fmt.Errorf("create user %s: %w", args[0], err)
			}
			return printUser(rt, user)
		},
	}
}

func userListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List users",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			users, err := c.ListIAMUsers()
			if err != nil {
				return fmt.Errorf("list users: %w", err)
			}

			rows := make([][]string, 0, len(users))
			for _, u := range users {
				rows = append(rows, []string{u.Name, userStatus(u), cmdutil.List(u.Groups, ""), cmdutil.List(u.Policies, ""), cmdutil.Timestamp(u.CreatedAt)})
			}
			return rt.PrintList(users, []string{"name", "status", "groups", "policies", "created"}, rows, "No users.")
		},
	}
}

func userGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <name>",
		Short: "Show a user with its groups and attached policies",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			user, err := c.GetIAMUser(args[0])
			if err != nil {
				return fmt.Errorf("get user %s: %w", args[0], err)
			}
			return printUser(rt, user)
		},
	}
}

func userDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a user and its access keys",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Delete user %q and its access keys? Clients using them stop working.", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteIAMUser(args[0]); err != nil {
				return fmt.Errorf("delete user %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"deleted": args[0]}, "Deleted user %q.", args[0])
		},
	}
}

func userToggleCommand(rt *cmdutil.Runtime, verb, short string, enabled bool) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <name>",
		Short: short,
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			user, err := c.SetIAMUserEnabled(args[0], enabled)
			if err != nil {
				return fmt.Errorf("%s user %s: %w", verb, args[0], err)
			}
			return printUser(rt, user)
		},
	}
}

func userPolicyCommand(rt *cmdutil.Runtime, verb, short string, call func(*client.Client, string, string) (*svc.User, error)) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <user> <policy>",
		Short: short,
		Args:  cmdutil.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			user, err := call(c, args[0], args[1])
			if err != nil {
				return fmt.Errorf("%s %s of user %s: %w", verb, args[1], args[0], err)
			}
			return printUser(rt, user)
		},
	}
}

func printUser(rt *cmdutil.Runtime, u *svc.User) error {
	return rt.PrintFields(u,
		cmdutil.Field{Name: "Name", Value: u.Name},
		cmdutil.Field{Name: "Status", Value: userStatus(*u)},
		cmdutil.Field{Name: "Groups", Value: cmdutil.List(u.Groups, "")},
		cmdutil.Field{Name: "Policies", Value: cmdutil.List(u.Policies, "")},
		cmdutil.Field{Name: "Created", Value: cmdutil.Timestamp(u.CreatedAt)},
	)
}

func userStatus(u svc.User) string {
	if u.Disabled {
		return "disabled"
	}
	return "enabled"
}
