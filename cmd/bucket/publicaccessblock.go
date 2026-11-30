package bucket

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var publicAccessBlockSetting = setting{
	name:  "public-access-block",
	title: "public access block",
	get: func(c *client.Client, name string) (any, error) {
		return c.GetPublicAccessBlock(name)
	},
	del: (*client.Client).DeletePublicAccessBlock,
}

func publicAccessBlockCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(publicAccessBlockSetting, "Manage the public access block, which overrides public flags and policies",
		settingGetCommand(rt, publicAccessBlockSetting),
		publicAccessBlockSetCommand(rt),
		settingDeleteCommand(rt, publicAccessBlockSetting),
	)
}

type accessBlockFlag struct {
	name  string
	usage string
	field func(*bucket.PublicAccessBlock) *bool
}

var accessBlockFlags = []accessBlockFlag{
	{name: "block-public-acls", usage: "refuse making the bucket public", field: func(p *bucket.PublicAccessBlock) *bool { return &p.BlockPublicAcls }},
	{name: "ignore-public-acls", usage: "ignore the bucket public flag for anonymous reads", field: func(p *bucket.PublicAccessBlock) *bool { return &p.IgnorePublicAcls }},
	{name: "block-public-policy", usage: "refuse bucket policies that grant public access", field: func(p *bucket.PublicAccessBlock) *bool { return &p.BlockPublicPolicy }},
	{name: "restrict-public-buckets", usage: "ignore public policy statements for anonymous requests", field: func(p *bucket.PublicAccessBlock) *bool { return &p.RestrictPublicBuckets }},
}

func publicAccessBlockSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var requested bucket.PublicAccessBlock

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Change public access block settings; the ones you do not pass keep their current value",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			changed := false
			for _, f := range accessBlockFlags {
				changed = changed || cmd.Flags().Changed(f.name)
			}
			if !changed {
				return cmdutil.NewUsageError(cmd, "nothing to change: pass at least one of --block-public-acls, --ignore-public-acls, --block-public-policy, --restrict-public-buckets")
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			current, err := currentAccessBlock(c, name)
			if err != nil {
				return fmt.Errorf("get public access block of bucket %s: %w", name, err)
			}

			for _, f := range accessBlockFlags {
				if cmd.Flags().Changed(f.name) {
					*f.field(&current) = *f.field(&requested)
				}
			}

			out, err := c.PutPublicAccessBlock(name, current)
			if err != nil {
				return fmt.Errorf("set public access block of bucket %s: %w", name, err)
			}
			return rt.PrintObject(out)
		},
	}

	for _, f := range accessBlockFlags {
		cmd.Flags().BoolVar(f.field(&requested), f.name, false, f.usage+" (true or false)")
	}
	return cmd
}

func currentAccessBlock(c *client.Client, name string) (bucket.PublicAccessBlock, error) {
	current, err := c.GetPublicAccessBlock(name)

	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code == response.CodeNoSuchPublicAccessBlock {
		return bucket.PublicAccessBlock{}, nil
	}
	if err != nil {
		return bucket.PublicAccessBlock{}, err
	}
	return *current, nil
}
