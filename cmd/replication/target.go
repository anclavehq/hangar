package replication

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sowahq/hangar/cmd/cmdutil"
	"github.com/sowahq/hangar/internal/service/replication"
)

const remoteSecretEnv = "HANGAR_REMOTE_SECRET_KEY"

func targetCommand(rt *cmdutil.Runtime, use string) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: use, Short: "Manage the remote S3 targets a bucket replicates to"},
		targetListCommand(rt),
		targetAddCommand(rt),
		targetDeleteCommand(rt),
	)
}

func targetListCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "list <bucket>",
		Short: "List the remote targets of a bucket",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := rt.Client()
			if err != nil {
				return err
			}

			targets, err := c.ListRemoteTargets(args[0])
			if err != nil {
				return fmt.Errorf("list remote targets of bucket %s: %w", args[0], err)
			}

			rows := make([][]string, 0, len(targets))
			for _, t := range targets {
				rows = append(rows, []string{t.ID, t.ARN, t.Endpoint, t.TargetBucket, t.Region, cmdutil.Timestamp(t.CreatedAt)})
			}
			return rt.PrintList(targets, []string{"id", "arn", "endpoint", "target bucket", "region", "created"}, rows, "No remote targets.")
		},
	}
}

func targetAddCommand(rt *cmdutil.Runtime) *cobra.Command {
	var in replication.TargetInput

	cmd := &cobra.Command{
		Use:   "add <bucket>",
		Short: "Declare a remote target and print its ARN; the secret key comes from " + remoteSecretEnv + " or stdin",
		Args:  cmdutil.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			secret, err := readRemoteSecret(rt)
			if err != nil {
				return err
			}
			in.SecretKey = secret

			c, err := rt.Client()
			if err != nil {
				return err
			}

			target, err := c.AddRemoteTarget(args[0], in)
			if err != nil {
				return fmt.Errorf("add remote target to bucket %s: %w", args[0], err)
			}

			for _, warning := range target.Warnings {
				rt.Warn("%s", warning)
			}
			return rt.PrintObject(target)
		},
	}
	cmd.Flags().StringVar(&in.Endpoint, "endpoint", "", "target S3 endpoint, e.g. https://s3.example.com")
	cmd.Flags().StringVar(&in.TargetBucket, "target-bucket", "", "bucket on the target")
	cmd.Flags().StringVar(&in.Region, "region", "us-east-1", "target region used for signing")
	cmd.Flags().StringVar(&in.AccessKeyID, "access-key", "", "access key id on the target")
	for _, name := range []string{"endpoint", "target-bucket", "access-key"} {
		_ = cmd.MarkFlagRequired(name) // defined above, marking cannot fail
	}
	return cmd
}

func targetDeleteCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bucket> <target-id>",
		Short: "Delete a remote target that no replication rule uses",
		Args:  cmdutil.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucketName, id := args[0], args[1]
			if err := rt.Confirm(fmt.Sprintf("Delete remote target %q of bucket %q?", id, bucketName)); err != nil {
				return err
			}

			c, err := rt.Client()
			if err != nil {
				return err
			}

			if err := c.RemoveRemoteTarget(bucketName, id); err != nil {
				return fmt.Errorf("delete remote target %s of bucket %s: %w", id, bucketName, err)
			}
			return rt.PrintResult(map[string]string{"bucket": bucketName, "deleted": id}, "Deleted remote target %q of bucket %q.", id, bucketName)
		},
	}
}

func readRemoteSecret(rt *cmdutil.Runtime) (string, error) {
	if secret := rt.Getenv(remoteSecretEnv); secret != "" {
		return secret, nil
	}

	if rt.InTerminal {
		fmt.Fprint(rt.Err, "Target secret key: ")
	}
	line, err := rt.Stdin().ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read secret key from stdin: %w", err)
	}

	secret := strings.TrimSpace(line)
	if secret == "" {
		return "", fmt.Errorf("secret key is required: set %s or pass it on stdin", remoteSecretEnv)
	}
	return secret, nil
}
