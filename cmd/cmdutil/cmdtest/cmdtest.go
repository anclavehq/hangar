// Package cmdtest runs one command tree in-process for package tests.
package cmdtest

import (
	"bytes"
	"strings"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

// Result is what a command printed and returned.
type Result struct {
	Stdout string
	Stderr string
	Err    error
}

// Execute builds the command with a buffered runtime and runs it with args.
func Execute(build func(*cmdutil.Runtime) *cobra.Command, args ...string) Result {
	var stdout, stderr bytes.Buffer
	rt := cmdutil.NewRuntime(cmdutil.IO{In: strings.NewReader(""), Out: &stdout, Err: &stderr})
	rt.Options.Output = cmdutil.FormatTable

	cmd := build(rt)
	cmd.SetArgs(append([]string{}, args...))
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true

	err := cmd.Execute()
	return Result{Stdout: stdout.String(), Stderr: stderr.String(), Err: err}
}
