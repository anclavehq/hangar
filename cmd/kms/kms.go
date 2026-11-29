package kms

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sowahq/hangar/cmd/common"
	"github.com/sowahq/hangar/internal/client"
	"github.com/sowahq/hangar/internal/service/sse"
	"github.com/urfave/cli/v2"
)

func Commands() []*cli.Command {
	return []*cli.Command{
		{
			Name:      "create",
			Usage:     "Create a KMS key for SSE-KMS",
			ArgsUsage: "[key-id]",
			Flags: []cli.Flag{
				common.ServerFlag(),
				&cli.StringFlag{Name: "description", Usage: "Free-form description of the key"},
			},
			Action: createKey,
		},
		{
			Name:   "list",
			Usage:  "List KMS keys",
			Flags:  []cli.Flag{common.ServerFlag()},
			Action: listKeys,
		},
		{
			Name:      "show",
			Usage:     "Show a KMS key with its status and latest version",
			ArgsUsage: "<key-id>",
			Flags:     []cli.Flag{common.ServerFlag()},
			Action:    showKey,
		},
		{
			Name:      "rotate",
			Usage:     "Add a new version to a KMS key: new objects use it, existing objects stay readable",
			ArgsUsage: "<key-id>",
			Flags:     []cli.Flag{common.ServerFlag()},
			Action:    rotateKey,
		},
		{
			Name:  "rewrap",
			Usage: "Re-seal stored data keys under the latest key version without re-encrypting data; resumes an interrupted run",
			Flags: []cli.Flag{
				common.ServerFlag(),
				&cli.StringFlag{Name: "bucket", Usage: "Only rewrap objects of this bucket"},
			},
			Action: startRewrap,
			Subcommands: []*cli.Command{
				{
					Name:   "status",
					Usage:  "Show the progress of the rewrap job",
					Flags:  []cli.Flag{common.ServerFlag()},
					Action: rewrapStatus,
				},
			},
		},
		{
			Name:      "enable",
			Usage:     "Enable a KMS key",
			ArgsUsage: "<key-id>",
			Flags:     []cli.Flag{common.ServerFlag()},
			Action:    enableKey,
		},
		{
			Name:      "disable",
			Usage:     "Disable a KMS key: objects encrypted with it can no longer be read or written",
			ArgsUsage: "<key-id>",
			Flags:     []cli.Flag{common.ServerFlag()},
			Action:    disableKey,
		},
	}
}

func createKey(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	key, err := apiClient.CreateKMSKey(client.CreateKMSKeyRequest{ID: c.Args().First(), Description: c.String("description")})
	if err != nil {
		return fmt.Errorf("failed to create kms key: %w", err)
	}

	return printJSON(key)
}

func listKeys(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	keys, err := apiClient.ListKMSKeys()
	if err != nil {
		return fmt.Errorf("failed to list kms keys: %w", err)
	}

	return printJSON(keys)
}

func showKey(c *cli.Context) error {
	return keyAction(c, "show", (*client.Client).GetKMSKey)
}

func rotateKey(c *cli.Context) error {
	return keyAction(c, "rotate", (*client.Client).RotateKMSKey)
}

func enableKey(c *cli.Context) error {
	return keyAction(c, "enable", (*client.Client).EnableKMSKey)
}

func disableKey(c *cli.Context) error {
	return keyAction(c, "disable", (*client.Client).DisableKMSKey)
}

func keyAction(c *cli.Context, verb string, call func(*client.Client, string) (*sse.KMSKey, error)) error {
	if c.NArg() == 0 {
		return fmt.Errorf("key id is required")
	}

	apiClient := client.NewClient(c.String("server"))

	key, err := call(apiClient, c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to %s kms key %s: %w", verb, c.Args().First(), err)
	}

	return printJSON(key)
}

func startRewrap(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	status, err := apiClient.StartKMSRewrap(client.StartKMSRewrapRequest{Bucket: c.String("bucket")})
	if err != nil {
		return fmt.Errorf("failed to start kms rewrap: %w", err)
	}

	return printJSON(status)
}

func rewrapStatus(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	status, err := apiClient.GetKMSRewrap()
	if err != nil {
		return fmt.Errorf("failed to read kms rewrap status: %w", err)
	}

	return printJSON(status)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
