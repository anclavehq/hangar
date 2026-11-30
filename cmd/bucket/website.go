package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var websiteSetting = setting{
	name:  "website",
	title: "website configuration",
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketWebsite(name)
	},
	del: (*client.Client).DeleteBucketWebsite,
}

func websiteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(websiteSetting, "Manage static website hosting",
		settingGetCommand(rt, websiteSetting),
		websiteSetCommand(rt),
		settingDeleteCommand(rt, websiteSetting),
	)
}

func websiteSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var cfg bucket.WebsiteConfig

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Serve a bucket as a static website",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketWebsite(args[0], &cfg)
			if err != nil {
				return fmt.Errorf("set website configuration of bucket %s: %w", args[0], err)
			}
			return rt.PrintObject(out)
		},
	}
	cmd.Flags().StringVar(&cfg.IndexDocument, "index", "", "index document suffix, e.g. index.html")
	cmd.Flags().StringVar(&cfg.ErrorDocument, "error", "", "error document key, e.g. error.html")
	_ = cmd.MarkFlagRequired("index") // defined above, marking cannot fail
	return cmd
}
