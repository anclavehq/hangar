package sse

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
			Name:   "list",
			Usage:  "Show the KMS default key used by SSE-S3 and the legacy SSE-S3 keyring",
			Flags:  []cli.Flag{common.ServerFlag()},
			Action: listKeys,
		},
		{
			Name:   "rotate",
			Usage:  "Rotate the KMS default key used by SSE-S3",
			Flags:  []cli.Flag{common.ServerFlag()},
			Action: rotateKey,
		},
	}
}

func listKeys(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	out, err := apiClient.ListSSEKeys()
	if err != nil {
		return fmt.Errorf("failed to list sse keys: %w", err)
	}

	return printJSON(out)
}

func rotateKey(c *cli.Context) error {
	apiClient := client.NewClient(c.String("server"))

	out, err := apiClient.RotateSSEKey()
	if err != nil {
		return fmt.Errorf("failed to rotate sse key: %w", err)
	}

	return printJSON(out)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
