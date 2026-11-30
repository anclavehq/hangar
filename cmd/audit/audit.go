package audit

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar audit`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "audit", Short: "Read the audit log of admin and security events"}, tailCommand(rt))
}

func tailCommand(rt *cmdutil.Runtime) *cobra.Command {
	var limit int

	cmd := &cobra.Command{
		Use:   "tail",
		Short: "Show the most recent audit events, oldest first",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			events, err := c.TailAudit(limit)
			if err != nil {
				return fmt.Errorf("read audit log: %w", err)
			}

			rows := make([][]string, 0, len(events))
			for _, e := range events {
				rows = append(rows, []string{cmdutil.Timestamp(e.TS), e.Action, e.Result, qualified(e.ActorType, e.Actor), qualified(e.TargetType, e.Target), e.IP, e.Error})
			}
			return rt.PrintList(events, []string{"time", "action", "result", "actor", "target", "ip", "error"}, rows, "No audit events.")
		},
	}
	cmd.Flags().IntVarP(&limit, "limit", "n", 100, "maximum number of events (at most 1000)")
	return cmd
}

func qualified(kind, name string) string {
	switch {
	case name == "":
		return kind
	case kind == "":
		return name
	default:
		return kind + ":" + name
	}
}
