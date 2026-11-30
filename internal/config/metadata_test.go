package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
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

func readSecretFile(t *testing.T, path string) string {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("secret %s: %v", path, err)
	}
	if info.Mode().Perm() != secretsFileMode {
		t.Fatalf("secret %s has mode %o", path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func TestGeneratedSecretsLiveOnEveryDrive(t *testing.T) {
	resetConfigForTest(t)
	cfg, dataDir, drives := driveSetConfig(t, 3, "")

	if err := StartServer(cfg); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	token := AdminToken()
	if token == "" {
		t.Fatal("no admin token generated")
	}

	dirs := []string{filepath.Join(dataDir, secretsDirName)}
	for _, d := range drives {
		dirs = append(dirs, driveSecretsDir(d))
	}
	for _, dir := range dirs {
		if got := readSecretFile(t, filepath.Join(dir, adminTokenFileName)); got != token {
			t.Fatalf("%s holds another admin token", dir)
		}
		readSecretFile(t, filepath.Join(dir, masterKeyFileName))
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != secretsDirMode {
			t.Fatalf("secrets dir %s: %v mode %o", dir, err, info.Mode().Perm())
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		lose string
	}{
		{name: "a drive lost its secrets", lose: driveSecretsDir(drives[0])},
		{name: "the data directory lost its secrets", lose: filepath.Join(dataDir, secretsDirName)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.RemoveAll(tc.lose); err != nil {
				t.Fatal(err)
			}
			if err := StartServer(cfg); err != nil {
				t.Fatalf("StartServer: %v", err)
			}
			defer database.Close()

			if AdminToken() != token {
				t.Fatal("admin token changed after losing a copy")
			}
			if got := readSecretFile(t, filepath.Join(tc.lose, adminTokenFileName)); got != token {
				t.Fatal("lost secret not written back")
			}
		})
	}
}

func TestOfflineCommandsLeaveSecretsOnDrivesAlone(t *testing.T) {
	resetConfigForTest(t)
	cfg, _, drives := driveSetConfig(t, 2, "")

	if err := StartServer(cfg); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	lost := driveSecretsDir(drives[0])
	if err := os.RemoveAll(lost); err != nil {
		t.Fatal(err)
	}
	resetConfigForTest(t)
	if err := OpenExisting(cfg); err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	defer database.Close()

	if _, err := os.Stat(lost); !os.IsNotExist(err) {
		t.Fatalf("an offline command wrote secrets onto a drive: %v", err)
	}
}

func TestConflictingSecretsRefuseToStart(t *testing.T) {
	resetConfigForTest(t)
	cfg, _, drives := driveSetConfig(t, 2, "")

	if err := StartServer(cfg); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(driveSecretsDir(drives[1]), adminTokenFileName)
	if err := os.WriteFile(path, []byte(strings.Repeat("b", 64)+"\n"), secretsFileMode); err != nil {
		t.Fatal(err)
	}
	resetConfigForTest(t)
	if err := StartServer(cfg); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("StartServer with differing tokens: %v", err)
	}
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
