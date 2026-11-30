package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

type versioningView struct {
	Bucket string `json:"bucket"`
	Status string `json:"status"`
}

func versioningCommand(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "versioning", Short: "Keep every version of overwritten and deleted objects"},
		versioningGetCommand(rt),
		versioningSetCommand(rt, "enable", "Enable versioning on a bucket", true),
		versioningSetCommand(rt, "suspend", "Suspend versioning: existing versions stay, new writes overwrite", false),
	)
}

func versioningGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show the versioning status of a bucket: enabled, suspended or off",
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
			return printVersioning(rt, details.BucketInfo)
		},
	}
}

func versioningSetCommand(rt *cmdutil.Runtime, verb, short string, enabled bool) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <bucket>",
		Short: short,
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.UpdateBucketVersioning(args[0], enabled)
			if err != nil {
				return fmt.Errorf("%s versioning of bucket %s: %w", verb, args[0], err)
			}
			return printVersioning(rt, *out)
		},
	}
}

func printVersioning(rt *cmdutil.Runtime, b bucket.BucketInfo) error {
	view := versioningView{Bucket: b.Name, Status: versioningState(b)}
	return rt.PrintFields(view,
		cmdutil.Field{Name: "Bucket", Value: view.Bucket},
		cmdutil.Field{Name: "Versioning", Value: view.Status},
	)
}
