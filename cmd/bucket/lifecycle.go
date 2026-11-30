package bucket

import (
	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/cmd/lifecycle"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var lifecycleSetting = setting{
	name:     "lifecycle",
	title:    "lifecycle configuration",
	document: true,
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketLifecycle(name)
	},
	del: (*client.Client).DeleteBucketLifecycle,
}

func lifecycleCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(lifecycleSetting, "Manage lifecycle rules (expiration, multipart abort)",
		settingGetCommand(rt, lifecycleSetting),
		documentSetCommand(rt, lifecycleSetting, `{"rules":[...]}`, func(c *client.Client, name string, raw []byte) (any, error) {
			var cfg bucket.LifecycleConfiguration
			if err := decodeDocument(raw, &cfg); err != nil {
				return nil, err
			}
			return c.PutBucketLifecycle(name, &cfg)
		}),
		settingDeleteCommand(rt, lifecycleSetting),
		legacyRunCommand(rt),
	)
}

func legacyRunCommand(rt *cmdutil.Runtime) *cobra.Command {
	run := lifecycle.StartCommand(rt, "run")
	run.AddCommand(lifecycle.StatusCommand(rt))
	return cmdutil.Deprecate(rt, run, "hangar lifecycle run start|status")
}
