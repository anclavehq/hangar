package bucket

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sowahq/hangar/cmd/common"
	"github.com/sowahq/hangar/internal/client"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/urfave/cli/v2"
)

func replicationCommand() *cli.Command {
	return &cli.Command{
		Name:  "replication",
		Usage: "Manage bucket replication rules",
		Subcommands: []*cli.Command{
			{
				Name:      "set",
				Usage:     "Set replication rules from a JSON file ({\"rules\":[...]})",
				ArgsUsage: "<bucket-name>",
				Flags: []cli.Flag{
					common.ServerFlag(),
					&cli.StringFlag{Name: "file", Required: true, Aliases: []string{"f"}, Usage: "Path to JSON file with the replication configuration"},
				},
				Action: setReplication,
			},
			{
				Name:      "get",
				Usage:     "Get replication rules",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    getReplication,
			},
			{
				Name:      "delete",
				Usage:     "Remove replication rules and stop replicating",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    deleteReplication,
			},
			{
				Name:      "resync",
				Usage:     "Send again every version missing or different on the targets",
				ArgsUsage: "<bucket-name>",
				Flags: []cli.Flag{
					common.ServerFlag(),
					&cli.StringFlag{Name: "target", Usage: "Target ARN to resync (default: every target of the bucket)"},
				},
				Action: resyncReplication,
			},
			{
				Name:      "status",
				Usage:     "Show replication progress per target",
				ArgsUsage: "[bucket-name]",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    replicationStatus,
			},
		},
	}
}

func setReplication(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	data, err := os.ReadFile(c.String("file"))
	if err != nil {
		return fmt.Errorf("read --file: %w", err)
	}
	var cfg bucket.ReplicationConfiguration
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse --file: %w", err)
	}

	out, err := client.NewClient(c.String("server")).PutBucketReplication(c.Args().First(), cfg)
	if err != nil {
		return fmt.Errorf("failed to set replication: %w", err)
	}
	printJSON("Replication set:", out)
	return nil
}

func getReplication(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	out, err := client.NewClient(c.String("server")).GetBucketReplication(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to get replication: %w", err)
	}
	printJSON("Replication:", out)
	return nil
}

func deleteReplication(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	if err := client.NewClient(c.String("server")).DeleteBucketReplication(c.Args().First()); err != nil {
		return fmt.Errorf("failed to delete replication: %w", err)
	}
	fmt.Printf("Replication removed from bucket '%s'\n", c.Args().First())
	return nil
}

func resyncReplication(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	if err := client.NewClient(c.String("server")).ResyncBucketReplication(c.Args().First(), c.String("target")); err != nil {
		return fmt.Errorf("failed to start resync: %w", err)
	}
	fmt.Printf("Resync started for bucket '%s'\n", c.Args().First())
	return nil
}

func replicationStatus(c *cli.Context) error {
	out, err := client.NewClient(c.String("server")).ReplicationStatus(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to get replication status: %w", err)
	}
	printJSON("Replication status:", out)
	return nil
}
