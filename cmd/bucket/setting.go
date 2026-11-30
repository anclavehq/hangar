package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
)

// setting describes one per-bucket configuration with get and delete calls on the admin API.
type setting struct {
	name  string
	title string
	get   func(c *client.Client, bucket string) (any, error)
	del   func(c *client.Client, bucket string) error
	// document settings print JSON in both formats so `get` output feeds `set -f -`.
	document bool
}

func settingGroup(s setting, short string, children ...*cobra.Command) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: s.name, Short: short}, children...)
}

func settingGetCommand(rt *cmdutil.Runtime, s setting) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show the " + s.title + " of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			value, err := s.get(c, args[0])
			if err != nil {
				return fmt.Errorf("get %s of bucket %s: %w", s.title, args[0], err)
			}
			return printSetting(rt, s, value)
		},
	}
}

func settingDeleteCommand(rt *cmdutil.Runtime, s setting) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bucket>",
		Short: "Remove the " + s.title + " of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := rt.Confirm(fmt.Sprintf("Remove the %s of bucket %q?", s.title, name)); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := s.del(c, name); err != nil {
				return fmt.Errorf("remove %s of bucket %s: %w", s.title, name, err)
			}
			return rt.PrintResult(map[string]string{"bucket": name, "deleted": s.name}, "Removed the %s of bucket %q.", s.title, name)
		},
	}
}

func printSetting(rt *cmdutil.Runtime, s setting, value any) error {
	if s.document {
		return cmdutil.WriteJSON(rt.Out, value)
	}
	return rt.PrintObject(value)
}
