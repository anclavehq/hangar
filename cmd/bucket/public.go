package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

type publicView struct {
	Bucket string `json:"bucket"`
	Public bool   `json:"public"`
}

func publicCommand(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "public", Short: "Allow or forbid anonymous reads of a bucket"},
		publicGetCommand(rt),
		publicSetCommand(rt),
	)
}

func publicGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show whether anonymous clients can read a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			details, err := c.GetBucket(args[0])
			if err != nil {
				return fmt.Errorf("get bucket %s: %w", args[0], err)
			}
			return printPublic(rt, details.BucketInfo)
		},
	}
}

func publicSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var enabled bool

	cmd := &cobra.Command{
		Use:   "set <bucket> --enabled=true|false",
		Short: "Make a bucket public or private",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.UpdateBucketPublic(args[0], enabled)
			if err != nil {
				return fmt.Errorf("set public access of bucket %s: %w", args[0], err)
			}
			return printPublic(rt, *out)
		},
	}
	cmd.Flags().BoolVar(&enabled, "enabled", false, "true to allow anonymous reads, false to forbid them")
	_ = cmd.MarkFlagRequired("enabled") // defined above, marking cannot fail
	return cmd
}

func printPublic(rt *cmdutil.Runtime, b bucket.BucketInfo) error {
	view := publicView{Bucket: b.Name, Public: b.Public}
	return rt.PrintFields(view,
		cmdutil.Field{Name: "Bucket", Value: view.Bucket},
		cmdutil.Field{Name: "Public", Value: cmdutil.YesNo(view.Public)},
	)
}
