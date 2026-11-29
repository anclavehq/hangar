package kms

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sowahq/hangar/cmd/common"
	"github.com/sowahq/hangar/internal/client"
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

func enableKey(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("key id is required")
	}

	apiClient := client.NewClient(c.String("server"))

	key, err := apiClient.EnableKMSKey(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to enable kms key %s: %w", c.Args().First(), err)
	}

	return printJSON(key)
}

func disableKey(c *cli.Context) error {
	if c.NArg() == 0 {
		return fmt.Errorf("key id is required")
	}

	apiClient := client.NewClient(c.String("server"))

	key, err := apiClient.DisableKMSKey(c.Args().First())
	if err != nil {
		return fmt.Errorf("failed to disable kms key %s: %w", c.Args().First(), err)
	}

	return printJSON(key)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
