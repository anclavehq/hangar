package bucket

import (
	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var corsSetting = setting{
	name:     "cors",
	title:    "CORS configuration",
	document: true,
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketCORS(name)
	},
	del: (*client.Client).DeleteBucketCORS,
}

func corsCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(corsSetting, "Manage CORS rules",
		settingGetCommand(rt, corsSetting),
		documentSetCommand(rt, corsSetting, `{"rules":[...]}`, func(c *client.Client, name string, raw []byte) (any, error) {
			var cfg bucket.CORSConfiguration
			if err := decodeDocument(raw, &cfg); err != nil {
				return nil, err
			}
			return c.PutBucketCORS(name, &cfg)
		}),
		settingDeleteCommand(rt, corsSetting),
	)
}
