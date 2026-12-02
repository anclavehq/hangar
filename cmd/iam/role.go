package iam

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	svc "github.com/anclavehq/hangar/internal/service/iam"
)

func roleCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		roleCreateCommand(rt),
		roleListCommand(rt),
		roleGetCommand(rt),
		roleDeleteCommand(rt),
		rolePolicyCommand(rt, "attach-policy", "Attach a policy to a role", (*client.Client).AttachIAMRolePolicy),
		rolePolicyCommand(rt, "detach-policy", "Detach a policy from a role", (*client.Client).DetachIAMRolePolicy),
		roleSetTrustCommand(rt),
	}
}

func roleCreateCommand(rt *cmdutil.Runtime) *cobra.Command {
	var maxSessionSeconds int

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a role; it cannot be assumed until a trust is set",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			role, err := c.CreateIAMRole(args[0], maxSessionSeconds)
			if err != nil {
				return fmt.Errorf("create role %s: %w", args[0], err)
			}
			return printRole(rt, role)
		},
	}
	cmd.Flags().IntVar(&maxSessionSeconds, "max-session-seconds", 0, "longest session the role allows, 900 to 43200 (default 3600)")
	return cmd
}

func roleListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List roles",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			roles, err := c.ListIAMRoles()
			if err != nil {
				return fmt.Errorf("list roles: %w", err)
			}

			rows := make([][]string, 0, len(roles))
			for _, r := range roles {
				rows = append(rows, []string{r.Name, fmt.Sprint(r.MaxSessionSeconds), cmdutil.List(r.Policies, ""), fmt.Sprint(len(r.Trust)), cmdutil.Timestamp(r.CreatedAt)})
			}
			return rt.PrintList(roles, []string{"name", "max session (s)", "policies", "trust entries", "created"}, rows, "No roles.")
		},
	}
}

func roleGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <name>",
		Short: "Show a role with its policies and trust",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			role, err := c.GetIAMRole(args[0])
			if err != nil {
				return fmt.Errorf("get role %s: %w", args[0], err)
			}
			return printRole(rt, role)
		},
	}
}

func roleDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a role and end its live sessions",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rt.Confirm(fmt.Sprintf("Delete role %q? Its live sessions stop working.", args[0])); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.DeleteIAMRole(args[0]); err != nil {
				return fmt.Errorf("delete role %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"deleted": args[0]}, "Deleted role %q.", args[0])
		},
	}
}

func rolePolicyCommand(rt *cmdutil.Runtime, verb, short string, call func(*client.Client, string, string) (*svc.Role, error)) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <role> <policy>",
		Short: short,
		Args:  cmdutil.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			role, err := call(c, args[0], args[1])
			if err != nil {
				return fmt.Errorf("%s %s of role %s: %w", verb, args[1], args[0], err)
			}
			return printRole(rt, role)
		},
	}
}

func roleSetTrustCommand(rt *cmdutil.Runtime) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "set-trust <role>",
		Short: "Replace who may assume a role, from a JSON array of user and oidc entries",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := cmdutil.ReadDocument(rt, file)
			if err != nil {
				return err
			}

			trust, err := parseTrust(raw)
			if err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			role, err := c.SetIAMRoleTrust(args[0], trust)
			if err != nil {
				return fmt.Errorf("set trust of role %s: %w", args[0], err)
			}
			return printRole(rt, role)
		},
	}
	cmdutil.FileFlag(cmd, &file, "trust")
	return cmd
}

func parseTrust(raw []byte) ([]svc.TrustEntry, error) {
	var trust []svc.TrustEntry

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&trust); err != nil {
		return nil, fmt.Errorf("parse trust document: it must be a JSON array of entries: %w", err)
	}
	return trust, nil
}

func printRole(rt *cmdutil.Runtime, r *svc.Role) error {
	return rt.PrintFields(r,
		cmdutil.Field{Name: "Name", Value: r.Name},
		cmdutil.Field{Name: "Max session", Value: fmt.Sprintf("%d seconds", r.MaxSessionSeconds)},
		cmdutil.Field{Name: "Policies", Value: cmdutil.List(r.Policies, "")},
		cmdutil.Field{Name: "Trust", Value: describeTrust(r.Trust)},
		cmdutil.Field{Name: "Created", Value: cmdutil.Timestamp(r.CreatedAt)},
	)
}

func describeTrust(entries []svc.TrustEntry) string {
	if len(entries) == 0 {
		return "none: the role cannot be assumed"
	}

	lines := make([]string, len(entries))
	for i, e := range entries {
		if e.Type == svc.TrustTypeUser {
			lines[i] = "user " + e.Name
			continue
		}
		lines[i] = "oidc " + e.Provider + describeClaims(e.Claims)
	}
	return strings.Join(lines, "; ")
}

func describeClaims(claims map[string][]string) string {
	if len(claims) == 0 {
		return " (no claims: matches no token)"
	}

	encoded, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	return " " + string(encoded)
}
