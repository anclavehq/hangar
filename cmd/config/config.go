package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/sowahq/hangar/internal/config"
	"github.com/urfave/cli/v2"
)

const configFileMode fs.FileMode = 0o600

const template = `# Hangar configuration. Every key is optional: the values below are the defaults.
# Any key can also be set from the environment, e.g. HANGAR_S3_BIND_ADDR or HANGAR_API_BIND_ADDR.
# Full reference: https://hangar.mth.lc/docs/configure/configuration/

# Where objects, the database and generated secrets (secrets/) live.
# data_directory = "data"

[api]
# Admin API. Keep it on loopback unless a reverse proxy or firewall protects it.
# bind_addr = "127.0.0.1:8080"
# admin_token: generated on first start into <data_directory>/secrets/admin-token.
# Prefer HANGAR_ADMIN_TOKEN or HANGAR_ADMIN_TOKEN_FILE over writing it here.

[s3]
# enabled = true
# bind_addr = ":9000"
# region = "us-east-1"

[tls]
# cert_file = "/etc/hangar/tls.crt"
# key_file = "/etc/hangar/tls.key"

[security]
# master_key: generated on first start into <data_directory>/secrets/master-key.
# For real protection supply it from HANGAR_MASTER_KEY or HANGAR_MASTER_KEY_FILE
# instead of keeping it next to the data.

[storage]
# Refuse writes when free disk space drops below this percentage.
# min_free_pct = 0
`

func Commands() []*cli.Command {
	return []*cli.Command{
		{
			Name:  "init",
			Usage: "Write a short commented configuration file",
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "path",
					Usage: "Where to write the file (must not exist)",
					Value: "config.toml",
				},
			},
			Action: initConfig,
		},
		{
			Name:   "check",
			Usage:  "Validate the configuration and environment without starting the server",
			Flags:  []cli.Flag{configFlag()},
			Action: checkConfig,
		},
		{
			Name:   "show",
			Usage:  "Print the effective configuration, secrets redacted, with the source of each value",
			Flags:  []cli.Flag{configFlag()},
			Action: showConfig,
		},
	}
}

func configFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "config",
		Aliases: []string{"c"},
		Usage:   "Path to the optional configuration file",
		Value:   "config.toml",
	}
}

func initConfig(c *cli.Context) error {
	path := c.String("path")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, configFileMode)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists: remove it or pick another --path", path)
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	if _, err := f.WriteString(template); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}

	fmt.Fprintf(c.App.Writer, "Wrote %s\n", path)
	return nil
}

func checkConfig(c *cli.Context) error {
	loaded, err := config.Check(c.String("config"))
	printWarnings(c, loaded)
	if err != nil {
		return err
	}

	if loaded.FileFound {
		fmt.Fprintf(c.App.Writer, "%s is valid\n", loaded.Path)
	} else {
		fmt.Fprintf(c.App.Writer, "No file at %s: the defaults and HANGAR_* environment variables are valid\n", loaded.Path)
	}
	return nil
}

func showConfig(c *cli.Context) error {
	loaded, err := config.Check(c.String("config"))
	if loaded == nil {
		return err
	}

	if renderErr := loaded.Render(c.App.Writer); renderErr != nil {
		return fmt.Errorf("render config: %w", renderErr)
	}
	printWarnings(c, loaded)
	return err
}

func printWarnings(c *cli.Context, loaded *config.LoadedConfig) {
	if loaded == nil {
		return
	}
	for _, warning := range loaded.Warnings {
		fmt.Fprintf(c.App.ErrWriter, "warning: %s\n", warning)
	}
}
