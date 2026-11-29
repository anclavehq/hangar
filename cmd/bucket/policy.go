package bucket

import (
	"fmt"
	"os"

	"github.com/urfave/cli/v2"

	"github.com/sowahq/hangar/cmd/common"
	"github.com/sowahq/hangar/internal/client"
	"github.com/sowahq/hangar/internal/service/bucket"
)

func policyCommand() *cli.Command {
	return &cli.Command{
		Name:  "policy",
		Usage: "Manage the bucket policy",
		Subcommands: []*cli.Command{
			{
				Name:      "set",
				Usage:     "Set the bucket policy from a JSON file",
				ArgsUsage: "<bucket-name>",
				Flags: []cli.Flag{
					common.ServerFlag(),
					&cli.StringFlag{Name: "file", Required: true, Usage: "Path to the policy JSON document"},
				},
				Action: setPolicy,
			},
			{
				Name:      "get",
				Usage:     "Print the bucket policy",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    getPolicy,
			},
			{
				Name:      "delete",
				Usage:     "Remove the bucket policy",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    deletePolicy,
			},
		},
	}
}

func setPolicy(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	raw, err := os.ReadFile(c.String("file"))
	if err != nil {
		return fmt.Errorf("read policy file %s: %w", c.String("file"), err)
	}

	if err := client.NewClient(c.String("server")).PutBucketPolicy(c.Args().First(), raw); err != nil {
		return fmt.Errorf("failed to set policy: %w", err)
	}
	fmt.Println("Policy set.")
	return nil
}

func getPolicy(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	raw, err := client.NewClient(c.String("server")).GetBucketPolicy(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to get policy: %w", err)
	}
	fmt.Println(string(raw))
	return nil
}

func deletePolicy(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	if err := client.NewClient(c.String("server")).DeleteBucketPolicy(c.Args().First()); err != nil {
		return fmt.Errorf("failed to delete policy: %w", err)
	}
	fmt.Println("Policy deleted.")
	return nil
}

func publicAccessBlockCommand() *cli.Command {
	return &cli.Command{
		Name:  "public-access-block",
		Usage: "Manage the bucket public access block",
		Subcommands: []*cli.Command{
			{
				Name:      "set",
				Usage:     "Set the public access block; omitted flags are false",
				ArgsUsage: "<bucket-name>",
				Flags: []cli.Flag{
					common.ServerFlag(),
					&cli.BoolFlag{Name: "block-public-acls", Usage: "Refuse making the bucket public"},
					&cli.BoolFlag{Name: "ignore-public-acls", Usage: "Ignore the bucket public flag for anonymous reads"},
					&cli.BoolFlag{Name: "block-public-policy", Usage: "Refuse bucket policies that grant public access"},
					&cli.BoolFlag{Name: "restrict-public-buckets", Usage: "Ignore public policy statements for anonymous requests"},
				},
				Action: setPublicAccessBlock,
			},
			{
				Name:      "get",
				Usage:     "Print the public access block",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    getPublicAccessBlock,
			},
			{
				Name:      "delete",
				Usage:     "Remove the public access block",
				ArgsUsage: "<bucket-name>",
				Flags:     []cli.Flag{common.ServerFlag()},
				Action:    deletePublicAccessBlock,
			},
		},
	}
}

func setPublicAccessBlock(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	cfg := bucket.PublicAccessBlock{
		BlockPublicAcls:       c.Bool("block-public-acls"),
		IgnorePublicAcls:      c.Bool("ignore-public-acls"),
		BlockPublicPolicy:     c.Bool("block-public-policy"),
		RestrictPublicBuckets: c.Bool("restrict-public-buckets"),
	}

	out, err := client.NewClient(c.String("server")).PutPublicAccessBlock(c.Args().First(), cfg)
	if err != nil {
		return fmt.Errorf("failed to set public access block: %w", err)
	}
	printJSON("Public access block set:", out)
	return nil
}

func getPublicAccessBlock(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	out, err := client.NewClient(c.String("server")).GetPublicAccessBlock(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to get public access block: %w", err)
	}
	printJSON("Public access block:", out)
	return nil
}

func deletePublicAccessBlock(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("bucket name is required")
	}

	if err := client.NewClient(c.String("server")).DeletePublicAccessBlock(c.Args().First()); err != nil {
		return fmt.Errorf("failed to delete public access block: %w", err)
	}
	fmt.Println("Public access block deleted.")
	return nil
}
