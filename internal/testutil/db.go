package testutil

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
)

// AllowUnauthenticatedAdmin is set by a package's TestMain to reach the admin API without a token.
var AllowUnauthenticatedAdmin bool

func SetupDB(t testing.TB) {
	t.Helper()
	if err := database.Init(t.TempDir(), false); err != nil {
		t.Fatalf("database.Init: %v", err)
	}
	t.Cleanup(func() {
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
}

func SetupServer(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.toml")
	contents := []byte(`data_directory = "` + tmp + `"

[api]
bind_addr = "127.0.0.1:0"
allow_unauthenticated_admin = ` + strconv.FormatBool(AllowUnauthenticatedAdmin) + `

[storage]
chunk_size = 1024
enable_compression = false
sync_writes = false

[garbage_collection]
interval_hours = 24
`)
	if err := os.WriteFile(cfg, contents, 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	if err := os.MkdirAll(config.ChunksPath(), 0755); err != nil {
		t.Fatalf("MkdirAll chunks: %v", err)
	}
	t.Cleanup(func() {
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
	return tmp
}
