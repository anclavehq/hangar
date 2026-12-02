package iam

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	svc "github.com/anclavehq/hangar/internal/service/iam"
)

func sessionCommands(rt *cmdutil.Runtime) []*cobra.Command {
	return []*cobra.Command{
		sessionListCommand(rt),
		sessionRevokeCommand(rt),
	}
}

func sessionListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the temporary credentials issued by STS that have not expired",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			sessions, err := c.ListIAMSessions()
			if err != nil {
				return fmt.Errorf("list sessions: %w", err)
			}

			rows := make([][]string, 0, len(sessions))
			for _, s := range sessions {
				rows = append(rows, []string{s.AccessKeyID, s.Role, s.SessionName, describeSource(s.Source), cmdutil.Timestamp(s.ExpiresAt)})
			}
			return rt.PrintList(sessions, []string{"access key id", "role", "session", "source", "expires"}, rows, "No sessions.")
		},
	}
}

func sessionRevokeCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <access-key-id>",
		Short: "Revoke a session: its credentials stop working at once",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.RevokeIAMSession(args[0]); err != nil {
				return fmt.Errorf("revoke session %s: %w", args[0], err)
			}
			return rt.PrintResult(map[string]string{"revoked": args[0]}, "Revoked session %q.", args[0])
		},
	}
}

func describeSource(source svc.SessionSource) string {
	if source.Type == svc.SourceUser {
		return "user " + source.User
	}
	return "oidc " + source.Provider + " " + source.Subject
}
