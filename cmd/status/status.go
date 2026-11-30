package status

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Command returns `hangar status`.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show server health, version and storage checks",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.GetStatus()
			if err != nil {
				return fmt.Errorf("get status: %w", err)
			}
			return rt.PrintObject(out)
		},
	}
}
