package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowahq/hangar/internal/database"
)

func driveSetConfig(t *testing.T, n int, extra string) (string, string, []string) {
	t.Helper()

	dataDir := t.TempDir()
	drivesRoot := t.TempDir()
	drives := make([]string, n)
	quoted := make([]string, n)
	for i := range drives {
		drives[i] = filepath.Join(drivesRoot, fmt.Sprintf("d%d", i))
		quoted[i] = fmt.Sprintf("%q", drives[i])
	}
	cfg := writeConfigFile(t, dataDir, fmt.Sprintf("\n[storage]\nsync_writes = false\ndrives = [%s]\n%s", strings.Join(quoted, ", "), extra))
	return cfg, dataDir, drives
}

func TestMetadataExistsOnDrivesKeepsOldDefaultsAndMasterKey(t *testing.T) {
	resetConfigForTest(t)
	cfg, dataDir, _ := driveSetConfig(t, 2, "metadata_copies = 2\n")

	if err := LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, storeDirName)); !os.IsNotExist(err) {
		t.Fatalf("a drive set keeps no store in the data directory: %v", err)
	}

	loaded, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !metadataExists(loaded.cfg) {
		t.Fatal("metadata copies on the drives not seen as an existing database")
	}

	resetConfigForTest(t)
	if err := OpenExisting(cfg); err != nil {
		t.Fatalf("OpenExisting with metadata on the drives: %v", err)
	}
}
