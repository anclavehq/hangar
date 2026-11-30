package cluster

import (
	"path/filepath"
	"testing"

	"github.com/anclavehq/hangar/cmd/cmdutil/cmdtest"
	"github.com/anclavehq/hangar/internal/config"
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
			if res := cmdtest.Execute(Command, "init", tt.flag, "10.0.0.1:7000", "--node-id", "n1", "--out", out); res.Err != nil {
				t.Fatalf("cluster init: %v", res.Err)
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
