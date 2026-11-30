package testutil

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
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

// SetupDriveSetServer is SetupServer with chunks spread over n drives; the caller opens the
// chunk backend. It returns the data directory and the drive paths.
func SetupDriveSetServer(t *testing.T, n, parity, chunkSize int) (string, []string) {
	t.Helper()
	tmp := t.TempDir()

	drives := make([]string, n)
	quoted := make([]string, n)
	for i := range drives {
		drives[i] = filepath.Join(tmp, "drive"+strconv.Itoa(i))
		quoted[i] = strconv.Quote(drives[i])
	}

	dataDir := filepath.Join(tmp, "data")
	cfg := filepath.Join(tmp, "config.toml")
	contents := []byte(`data_directory = ` + strconv.Quote(dataDir) + `

[api]
bind_addr = "127.0.0.1:0"
allow_unauthenticated_admin = ` + strconv.FormatBool(AllowUnauthenticatedAdmin) + `

[storage]
chunk_size = ` + strconv.Itoa(chunkSize) + `
enable_compression = false
sync_writes = false
drives = [` + strings.Join(quoted, ", ") + `]
parity = ` + strconv.Itoa(parity) + `
`)
	if err := os.WriteFile(cfg, contents, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	t.Cleanup(func() {
		config.SetStorageDrivesForTest(nil, 0)
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
	return dataDir, drives
}
