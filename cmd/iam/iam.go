package iam

import (
	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar iam`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "iam", Short: "Manage users, groups, roles and the policies that authorize them"},
		cmdutil.Group(&cobra.Command{Use: "user", Short: "Create and manage users"}, userCommands(rt)...),
		cmdutil.Group(&cobra.Command{Use: "group", Short: "Create and manage groups of users"}, groupCommands(rt)...),
		cmdutil.Group(&cobra.Command{Use: "policy", Short: "Create and manage identity policies"}, policyCommands(rt)...),
		cmdutil.Group(&cobra.Command{Use: "role", Short: "Create and manage roles that STS sessions assume"}, roleCommands(rt)...),
		cmdutil.Group(&cobra.Command{Use: "session", Short: "List and revoke temporary credentials issued by STS"}, sessionCommands(rt)...),
	)
}
