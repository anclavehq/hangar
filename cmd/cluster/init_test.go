package cluster

import (
	"path/filepath"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/urfave/cli/v2"
)

func TestInitWritesCurrentKeyNames(t *testing.T) {
	tests := []struct {
		name string
		flag string
	}{
		{name: "bind-addr flag", flag: "--bind-addr"},
		{name: "deprecated listen flag", flag: "--listen"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "cluster.toml")
			app := &cli.App{Commands: Commands()}
			if err := app.Run([]string{"hangar", "init", tt.flag, "10.0.0.1:7000", "--node-id", "n1", "-o", out}); err != nil {
				t.Fatalf("cluster init: %v", err)
			}

			loaded, err := config.Load(out)
			if err != nil {
				t.Fatalf("Load generated block: %v", err)
			}
			if len(loaded.Warnings) != 0 {
				t.Errorf("generated block uses deprecated keys: %v", loaded.Warnings)
			}
		})
	}
}
