package bucket

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
)

type putDocument func(c *client.Client, bucket string, raw []byte) (any, error)

// documentSetCommand builds `set <bucket> -f <file>` for settings written as a JSON document.
func documentSetCommand(rt *cmdutil.Runtime, s setting, shape string, put putDocument) *cobra.Command {
	var file string

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Set the " + s.title + " of a bucket from a JSON document " + shape,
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

			out, err := put(c, args[0], raw)
			if err != nil {
				return fmt.Errorf("set %s of bucket %s: %w", s.title, args[0], err)
			}
			return printSetting(rt, s, out)
		},
	}
	cmdutil.FileFlag(cmd, &file, s.title)
	return cmd
}

func decodeDocument(raw []byte, target any) error {
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("parse JSON document: %w", err)
	}
	return nil
}
