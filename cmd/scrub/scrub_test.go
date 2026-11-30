package scrub

import (
	"os"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"
)

func TestRunWithoutDatabaseWritesNothing(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "default config path", args: []string{"hangar", "run"}},
		{name: "misspelled config path", args: []string{"hangar", "run", "-c", "confg.toml"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)

			app := &cli.App{Commands: Commands()}
			err := app.Run(tt.args)
			if err == nil || !strings.Contains(err.Error(), "no Hangar database") {
				t.Fatalf("scrub run: err=%v want no Hangar database", err)
			}

			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("scrub run left files behind: %v", entries)
			}
		})
	}
}
