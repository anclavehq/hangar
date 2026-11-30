package root

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/accesskey"
	"github.com/anclavehq/hangar/cmd/audit"
	"github.com/anclavehq/hangar/cmd/backup"
	"github.com/anclavehq/hangar/cmd/bucket"
	"github.com/anclavehq/hangar/cmd/cluster"
	"github.com/anclavehq/hangar/cmd/cmdutil"
	configCmd "github.com/anclavehq/hangar/cmd/config"
	"github.com/anclavehq/hangar/cmd/healthcheck"
	"github.com/anclavehq/hangar/cmd/kms"
	"github.com/anclavehq/hangar/cmd/lifecycle"
	"github.com/anclavehq/hangar/cmd/replication"
	"github.com/anclavehq/hangar/cmd/scrub"
	"github.com/anclavehq/hangar/cmd/status"
	storageCmd "github.com/anclavehq/hangar/cmd/storage"
	"github.com/anclavehq/hangar/internal/version"
)

const (
	defaultServer  = "http://127.0.0.1:8080"
	defaultTimeout = 30 * time.Second

	serverEnv = "HANGAR_SERVER"
	outputEnv = "HANGAR_OUTPUT"
)

// Execute runs the CLI with the process arguments and exits with its exit code.
func Execute() {
	os.Exit(Run(os.Args[1:], cmdutil.StdIO()))
}

// Run executes one CLI invocation and returns its exit code.
func Run(args []string, streams cmdutil.IO) int {
	rt := cmdutil.NewRuntime(streams)
	root := NewCommand(rt)

	started := false
	markRuns(root, &started)

	root.SetArgs(append([]string{}, args...))
	cmd, err := root.ExecuteC()
	if err == nil {
		return cmdutil.ExitOK
	}

	if !started {
		err = asUsageError(cmd, err)
		rt.Options.Output = outputFromArgs(args, rt.Options.Output)
	}
	return rt.Fail(err)
}

// outputFromArgs finds --output in args when flag parsing stopped before reaching it,
// so a JSON reader still gets a JSON error for a mistyped flag.
func outputFromArgs(args []string, current string) string {
	for i, arg := range args {
		switch {
		case arg == "--":
			return current
		case (arg == "-o" || arg == "--output") && i+1 < len(args):
			current = args[i+1]
		case strings.HasPrefix(arg, "--output="):
			current = strings.TrimPrefix(arg, "--output=")
		case strings.HasPrefix(arg, "-o") && len(arg) > 2 && !strings.HasPrefix(arg, "--"):
			current = strings.TrimPrefix(strings.TrimPrefix(arg, "-o"), "=")
		}
	}
	return current
}

func init() {
	cobra.EnableCommandSorting = false
}

// NewCommand builds the whole command tree bound to rt.
func NewCommand(rt *cmdutil.Runtime) *cobra.Command {
	root := &cobra.Command{
		Use:           "hangar",
		Short:         "Hangar: a light, fast S3-compatible object store",
		Version:       version.String(),
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if rt.Options.Output != cmdutil.FormatTable && rt.Options.Output != cmdutil.FormatJSON {
				return cmdutil.NewUsageError(cmd, "invalid --output %q: use table or json", rt.Options.Output)
			}
			return nil
		},
	}
	root.SetIn(rt.In)
	root.SetOut(rt.Out)
	root.SetErr(rt.Err)
	root.SetVersionTemplate("hangar {{.Version}}\n")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return cmdutil.NewUsageError(cmd, "%s", err.Error())
	})

	bindGlobalFlags(root, rt)

	cmdutil.Group(root,
		serverCommand(),
		status.Command(rt),
		healthcheck.Command(rt),
		versionCommand(rt),
		configCmd.Command(rt),
		bucket.Command(rt, replication.LegacyBucketCommands(rt)...),
		lifecycle.Command(rt),
		replication.Command(rt),
		accesskey.Command(rt),
		kms.Command(rt),
		audit.Command(rt),
		backup.Command(rt),
		scrub.Command(rt),
		storageCmd.Command(rt),
		cluster.Command(rt),
		accesskey.LegacyCommand(rt),
		kms.LegacySSECommand(rt),
		docsCommand(),
	)

	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	applyHelp(root)
	return root
}

func bindGlobalFlags(root *cobra.Command, rt *cmdutil.Runtime) {
	flags := root.PersistentFlags()
	flags.StringVarP(&rt.Options.Server, "server", "s", envOr(rt, serverEnv, defaultServer), "admin API URL (env "+serverEnv+")")
	flags.StringVar(&rt.Options.Token, "token", "", "admin token (default: HANGAR_ADMIN_TOKEN, HANGAR_ADMIN_TOKEN_FILE, then data/secrets/admin-token for a loopback server)")
	flags.StringVarP(&rt.Options.Output, "output", "o", envOr(rt, outputEnv, cmdutil.FormatTable), "output format: table or json (env "+outputEnv+")")
	flags.BoolVarP(&rt.Options.Yes, "yes", "y", false, "confirm destructive commands without prompting")
	flags.DurationVar(&rt.Options.Timeout, "timeout", defaultTimeout, "admin API request timeout")
	flags.StringVar(&rt.Options.CAFile, "ca-file", "", "PEM CA bundle to trust for an https admin API")
	flags.BoolVar(&rt.Options.NoColor, "no-color", false, "disable colors (also NO_COLOR)")
}

func envOr(rt *cmdutil.Runtime, name, fallback string) string {
	if value := rt.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// markRuns records whether a command body ran: an error before that is a usage error.
func markRuns(cmd *cobra.Command, started *bool) {
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(c *cobra.Command, args []string) error {
			*started = true
			return run(c, args)
		}
	}
	if run := cmd.Run; run != nil {
		cmd.Run = func(c *cobra.Command, args []string) {
			*started = true
			run(c, args)
		}
	}
	for _, child := range cmd.Commands() {
		markRuns(child, started)
	}
}

func asUsageError(cmd *cobra.Command, err error) error {
	var usageErr *cmdutil.UsageError
	if errors.As(err, &usageErr) {
		return err
	}
	return cmdutil.NewUsageError(cmd, "%s", err.Error())
}

func serverCommand() *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "server",
		Short: "Start the object storage server",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServer(configPath)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	return cmd
}

type versionInfo struct {
	Version   string `json:"version"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

func versionCommand(rt *cmdutil.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the Hangar version and the Go version it was built with",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			info := versionInfo{
				Version:   version.String(),
				GoVersion: runtime.Version(),
				Platform:  runtime.GOOS + "/" + runtime.GOARCH,
			}
			return rt.PrintFields(info,
				cmdutil.Field{Name: "Version", Value: info.Version},
				cmdutil.Field{Name: "Go", Value: info.GoVersion},
				cmdutil.Field{Name: "Platform", Value: info.Platform},
			)
		},
	}
}
