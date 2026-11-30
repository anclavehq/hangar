package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/config"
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

type checkResult struct {
	Path      string   `json:"path"`
	FileFound bool     `json:"file_found"`
	Valid     bool     `json:"valid"`
	Warnings  []string `json:"warnings"`
}

// Command returns `hangar config`; none of its subcommands starts the server or touches the data directory.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	return cmdutil.Group(&cobra.Command{Use: "config", Short: "Write, validate and inspect the configuration"},
		initCommand(rt),
		checkCommand(rt),
		showCommand(rt),
	)
}

func initCommand(rt *cmdutil.Runtime) *cobra.Command {
	var path string

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a short commented configuration file (mode 0600)",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := writeTemplate(path); err != nil {
				return err
			}
			return rt.PrintResult(map[string]string{"written": path}, "Wrote %s", path)
		},
	}
	cmd.Flags().StringVar(&path, "path", cmdutil.DefaultConfigPath, "where to write the file; it must not exist")
	return cmd
}

func writeTemplate(path string) error {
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
	return nil
}

func checkCommand(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Validate the configuration file and HANGAR_* environment without starting the server",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			loaded, err := config.Check(configPath)
			if !rt.JSON() {
				printWarnings(rt, loaded)
			}
			if err != nil {
				return err
			}

			result := checkResult{Path: loaded.Path, FileFound: loaded.FileFound, Valid: true, Warnings: loaded.Warnings}
			if result.Warnings == nil {
				result.Warnings = []string{}
			}
			if loaded.FileFound {
				return rt.PrintResult(result, "%s is valid", loaded.Path)
			}
			return rt.PrintResult(result, "No file at %s: the defaults and HANGAR_* environment variables are valid", loaded.Path)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	return cmd
}

func showCommand(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration as TOML, secrets redacted, with the source of each value",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			loaded, err := config.Check(configPath)
			if loaded == nil {
				return err
			}

			if renderErr := loaded.Render(rt.Out); renderErr != nil {
				return fmt.Errorf("render config: %w", renderErr)
			}
			printWarnings(rt, loaded)
			return err
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	return cmd
}

func printWarnings(rt *cmdutil.Runtime, loaded *config.LoadedConfig) {
	if loaded == nil {
		return
	}
	for _, warning := range loaded.Warnings {
		rt.Warn("%s", warning)
	}
}
