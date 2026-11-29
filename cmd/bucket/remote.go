package bucket

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/sowahq/hangar/cmd/common"
	"github.com/sowahq/hangar/internal/client"
	"github.com/sowahq/hangar/internal/service/replication"
	"github.com/urfave/cli/v2"
)

const remoteSecretEnv = "HANGAR_REMOTE_SECRET_KEY"

func remoteCommand() *cli.Command {
	return &cli.Command{
		Name:  "remote",
		Usage: "Manage the remote targets a bucket replicates to",
		Subcommands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "Declare a remote target and print its ARN (secret key read from " + remoteSecretEnv + " or stdin)",
				ArgsUsage: "<bucket-name>",
				Flags: []cli.Flag{
					common.ServerFlag(),
					&cli.StringFlag{Name: "endpoint", Required: true, Usage: "Target S3 endpoint, e.g. https://s3.example.com"},
					&cli.StringFlag{Name: "target-bucket", Required: true, Usage: "Bucket on the target"},
					&cli.StringFlag{Name: "region", Value: "us-east-1", Usage: "Target region used for signing"},
					&cli.StringFlag{Name: "access-key", Required: true, Usage: "Access key id on the target"},
				},
				Action: addRemote,
			},
			{
				Name:      "list",
				Usage:     "List the remote targets of a bucket",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    listRemotes,
			},
			{
				Name:      "remove",
				Usage:     "Remove a remote target no replication rule uses",
				ArgsUsage: "<bucket-name> <target-id>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    removeRemote,
			},
		},
	}
}

func readRemoteSecret() (string, error) {
	if secret := os.Getenv(remoteSecretEnv); secret != "" {
		return secret, nil
	}

	fmt.Fprintln(os.Stderr, "Target secret key:")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	secret := strings.TrimSpace(line)
	if secret == "" {
		return "", fmt.Errorf("secret key is required (set %s or pass it on stdin): %w", remoteSecretEnv, err)
	}
	return secret, nil
}

func addRemote(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	secret, err := readRemoteSecret()
	if err != nil {
		return err
	}

	target, err := client.NewClient(c.String("server")).AddRemoteTarget(c.Args().First(), replication.TargetInput{
		Endpoint:     c.String("endpoint"),
		TargetBucket: c.String("target-bucket"),
		Region:       c.String("region"),
		AccessKeyID:  c.String("access-key"),
		SecretKey:    secret,
	})
	if err != nil {
		return fmt.Errorf("failed to add remote target: %w", err)
	}
	printJSON("Remote target added:", target)
	return nil
}

func listRemotes(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	targets, err := client.NewClient(c.String("server")).ListRemoteTargets(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to list remote targets: %w", err)
	}
	printJSON("Remote targets:", targets)
	return nil
}

func removeRemote(c *cli.Context) error {
	if c.NArg() < 2 {
		return fmt.Errorf("bucket name and target id are required")
	}

	if err := client.NewClient(c.String("server")).RemoveRemoteTarget(c.Args().Get(0), c.Args().Get(1)); err != nil {
		return fmt.Errorf("failed to remove remote target: %w", err)
	}
	fmt.Printf("Remote target '%s' removed from bucket '%s'\n", c.Args().Get(1), c.Args().First())
	return nil
}
