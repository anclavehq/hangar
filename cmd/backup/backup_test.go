package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/cmd/cmdutil/cmdtest"
)

func TestLoadLayoutUsesServerDefaultsAndEnv(t *testing.T) {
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

			layout, err := loadLayout(path)
			if err != nil {
				t.Fatalf("loadLayout: %v", err)
			}
			if got := layout.DataDir; got != tt.want {
				t.Errorf("data dir = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadLayoutFollowsStorageDrives(t *testing.T) {
	tests := []struct {
		name       string
		drives     string
		wantChunks string
		wantDrives int
	}{
		{name: "no drives", wantChunks: ""},
		{name: "one drive holds the chunks", drives: "\"/mnt/a\"", wantChunks: "/mnt/a/chunks"},
		{name: "drive set", drives: "\"/mnt/a\", \"/mnt/b\", \"/mnt/c\"", wantDrives: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			body := "data_directory = \"/srv/hangar\"\n"
			if tt.drives != "" {
				body += "\n[storage]\ndrives = [" + tt.drives + "]\n"
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}

			layout, err := loadLayout(path)
			if err != nil {
				t.Fatalf("loadLayout: %v", err)
			}
			if layout.ChunksDir != tt.wantChunks || len(layout.Drives) != tt.wantDrives {
				t.Fatalf("layout = %+v, want chunks %q and %d drives", layout, tt.wantChunks, tt.wantDrives)
			}
		})
	}
}

func TestCreateWithoutDataWritesNothing(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	err := cmdtest.Execute(Command, "create", filepath.Join(root, "out")).Err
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

func TestLoadLayoutNamesTheClusterNodeOnlyInClusterMode(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "cluster node", body: "[cluster]\nenabled = true\nnode_id = \"node-a\"\n", want: "node-a"},
		{name: "cluster mode off", body: "[cluster]\nenabled = false\nnode_id = \"node-a\"\n"},
		{name: "single server"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte("data_directory = \"/srv/hangar\"\n"+tt.body), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}

			layout, err := loadLayout(path)
			if err != nil {
				t.Fatalf("loadLayout: %v", err)
			}
			if layout.NodeID != tt.want {
				t.Fatalf("node id = %q, want %q", layout.NodeID, tt.want)
			}
		})
	}
}

func TestClusterBackupNeedsAnAbsoluteDirectory(t *testing.T) {
	err := createClusterBackup(nil, "backups/today")
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative directory: %v", err)
	}
}
