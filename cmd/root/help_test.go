package root

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
)

func TestEveryCommandHasHelpAndExamples(t *testing.T) {
	root := NewCommand(cmdutil.NewRuntime(cmdutil.IO{}))

	known := map[string]bool{}
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Hidden || cmd.Name() == "help" || cmd.Parent() != nil && cmd.Parent().Name() == "completion" {
			return
		}

		path := strings.TrimPrefix(cmd.CommandPath(), "hangar ")
		known[path] = true

		if cmd.Short == "" {
			t.Errorf("%s has no short description", cmd.CommandPath())
		}
		if !cmdutil.IsGroup(cmd) && cmd.Example == "" {
			t.Errorf("%s has no example", cmd.CommandPath())
		}
		for _, line := range strings.Split(cmd.Example, "\n") {
			if line != "" && !strings.Contains(line, "hangar ") {
				t.Errorf("%s example %q does not run hangar", cmd.CommandPath(), line)
			}
		}

		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)

	for path := range helpTexts {
		if !known[path] {
			t.Errorf("help text for %q matches no visible command", path)
		}
	}
}
