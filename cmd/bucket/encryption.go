package bucket

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/client"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

var encryptionSetting = setting{
	name:  "encryption",
	title: "default encryption",
	get: func(c *client.Client, name string) (any, error) {
		return c.GetBucketEncryption(name)
	},
	del: (*client.Client).DeleteBucketEncryption,
}

func encryptionCommand(rt *cmdutil.Runtime) *cobra.Command {
	return settingGroup(encryptionSetting, "Manage the default encryption of new objects (SSE-S3 or SSE-KMS)",
		settingGetCommand(rt, encryptionSetting),
		encryptionSetCommand(rt),
		settingDeleteCommand(rt, encryptionSetting),
	)
}

func encryptionSetCommand(rt *cmdutil.Runtime) *cobra.Command {
	var cfg bucket.EncryptionConfig

	cmd := &cobra.Command{
		Use:   "set <bucket>",
		Short: "Set the default encryption of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			out, err := c.PutBucketEncryption(args[0], &cfg)
			if err != nil {
				return fmt.Errorf("set default encryption of bucket %s: %w", args[0], err)
			}
			return rt.PrintObject(out)
		},
	}
	cmd.Flags().StringVar(&cfg.Algorithm, "algorithm", "AES256", "AES256 (SSE-S3) or aws:kms (SSE-KMS)")
	cmd.Flags().StringVar(&cfg.KMSKeyID, "kms-key-id", "", "KMS key used with aws:kms (default: the server's default key)")
	cmd.Flags().BoolVar(&cfg.BucketKeyEnabled, "bucket-key-enabled", false, "report S3 Bucket Keys as enabled")
	return cmd
}
