package cmdutil

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// NewUsageError builds a UsageError carrying cmd's usage line.
func NewUsageError(cmd *cobra.Command, format string, args ...any) *UsageError {
	return &UsageError{
		Message: fmt.Sprintf(format, args...),
		Usage:   cmd.UseLine(),
		Command: cmd.CommandPath(),
	}
}

// ExactArgs requires exactly n positional arguments, named after the placeholders in Use.
func ExactArgs(n int) cobra.PositionalArgs {
	return RangeArgs(n, n)
}

// RangeArgs requires between min and max positional arguments.
func RangeArgs(min, max int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < min {
			return NewUsageError(cmd, "missing argument %s", argName(cmd, len(args)))
		}
		if len(args) > max {
			return NewUsageError(cmd, "unexpected argument %q", args[max])
		}
		return nil
	}
}

func argName(cmd *cobra.Command, index int) string {
	placeholders := strings.Fields(cmd.Use)[1:]
	if index < len(placeholders) {
		return placeholders[index]
	}
	return fmt.Sprintf("#%d", index+1)
}

const groupAnnotation = "hangar/group"

// IsGroup reports whether cmd only dispatches to subcommands.
func IsGroup(cmd *cobra.Command) bool {
	return cmd.Annotations[groupAnnotation] == "true"
}

// Group makes cmd a command group: alone it prints its help, with an unknown subcommand it fails
// with a usage error instead of cobra's default of printing help and exiting 0.
func Group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	cmd.AddCommand(children...)
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[groupAnnotation] = "true"
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if len(args) == 0 {
			return c.Help()
		}

		message := fmt.Sprintf("unknown command %q for %q", args[0], c.CommandPath())
		if suggestions := c.SuggestionsFor(args[0]); len(suggestions) > 0 {
			message += fmt.Sprintf(" (did you mean %q?)", suggestions[0])
		}
		return NewUsageError(c, "%s", message)
	}
	return cmd
}

// Deprecate hides cmd and makes every command under it warn on stderr before running.
func Deprecate(rt *Runtime, cmd *cobra.Command, replacement string) *cobra.Command {
	cmd.Hidden = true

	var wrap func(c *cobra.Command)
	wrap = func(c *cobra.Command) {
		if run := c.RunE; run != nil {
			c.RunE = func(cc *cobra.Command, args []string) error {
				if len(args) > 0 || !IsGroup(cc) {
					rt.Warn("'%s' is deprecated and will be removed in the next release: use '%s'", cc.CommandPath(), replacement)
				}
				return run(cc, args)
			}
		}
		for _, child := range c.Commands() {
			wrap(child)
		}
	}
	wrap(cmd)

	return cmd
}

// ReadDocument reads the file named by a --file flag, or stdin for "-".
func ReadDocument(rt *Runtime, path string) ([]byte, error) {
	if path == "-" {
		data, err := io.ReadAll(rt.Stdin())
		if err != nil {
			return nil, fmt.Errorf("read document from stdin: %w", err)
		}
		return data, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read document: %w", err)
	}
	return data, nil
}

// FileFlag adds the --file/-f flag every document command shares and marks it required.
func FileFlag(cmd *cobra.Command, target *string, what string) {
	cmd.Flags().StringVarP(target, "file", "f", "", "path to the "+what+" JSON document, or - for stdin")
	_ = cmd.MarkFlagRequired("file") // the flag is defined on the line above, so marking cannot fail
}
