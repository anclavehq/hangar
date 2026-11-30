package bucket

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var taggingSetting = setting{
	name:  "tagging",
	title: "tags",
	del:   (*client.Client).DeleteBucketTagging,
}

func taggingCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(taggingSetting, "Manage bucket tags",
		taggingGetCommand(rt),
		taggingSetCommand(rt),
		settingDeleteCommand(rt, taggingSetting),
	)
}

func taggingGetCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bucket>",
		Short: "Show the tags of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			tags, err := c.GetBucketTagging(args[0])
			if err != nil {
				return fmt.Errorf("get tags of bucket %s: %w", args[0], err)
			}
			return printTags(rt, tags)
		},
	}
}

func taggingSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var pairs []string

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Replace every tag of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tags, err := parseTags(cmd, pairs)
			if err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketTagging(args[0], tags)
			if err != nil {
				return fmt.Errorf("set tags of bucket %s: %w", args[0], err)
			}
			return printTags(rt, out)
		},
	}
	cmd.Flags().StringArrayVarP(&pairs, "tag", "t", nil, "tag as key=value; repeat for several")
	_ = cmd.MarkFlagRequired("tag") // defined above, marking cannot fail
	return cmd
}

func parseTags(cmd *cobra.Command, pairs []string) ([]bucket.Tag, error) {
	tags := make([]bucket.Tag, 0, len(pairs))
	for _, pair := range pairs {
		key, value, found := strings.Cut(pair, "=")
		if !found || key == "" {
			return nil, cmdutil.NewUsageError(cmd, "invalid --tag %q: expected key=value", pair)
		}
		tags = append(tags, bucket.Tag{Key: key, Value: value})
	}
	return tags, nil
}

func printTags(rt *cmdutil.Runtime, tags []bucket.Tag) error {
	rows := make([][]string, 0, len(tags))
	for _, tag := range tags {
		rows = append(rows, []string{tag.Key, tag.Value})
	}
	return rt.PrintList(tags, []string{"key", "value"}, rows, "No tags.")
}
