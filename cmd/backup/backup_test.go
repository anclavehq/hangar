package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"
)

func TestLoadDataDirUsesServerDefaultsAndEnv(t *testing.T) {
	tests := []struct {
		name string
		body string
		env  string
		want string
	}{
		{name: "no config file uses the server default", want: "data"},
		{name: "file value", body: "data_directory = \"/srv/hangar\"\n", want: "/srv/hangar"},
		{name: "env wins over the file", body: "data_directory = \"/srv/hangar\"\n", env: "/mnt/hangar", want: "/mnt/hangar"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HANGAR_DATA_DIRECTORY", tt.env)
			path := filepath.Join(t.TempDir(), "config.toml")
			if tt.body != "" {
				if err := os.WriteFile(path, []byte(tt.body), 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
			}

			got, err := loadDataDir(path)
			if err != nil {
				t.Fatalf("loadDataDir: %v", err)
			}
			if got != tt.want {
				t.Errorf("data dir = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCreateWithoutDataWritesNothing(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	app := &cli.App{Commands: Commands()}
	err := app.Run([]string{"hangar", "create", "-o", filepath.Join(root, "out")})
	if err == nil || !strings.Contains(err.Error(), "source store missing") {
		t.Fatalf("create: err=%v want source store missing", err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("backup create left files behind: %v", entries)
	}
}
