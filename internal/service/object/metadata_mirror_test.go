package object

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
)

func writeMirrorConfig(t *testing.T, path, dataDir string, drives []string) {
	t.Helper()

	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	body := "data_directory = " + strconv.Quote(dataDir) + `

[api]
bind_addr = "127.0.0.1:0"
allow_unauthenticated_admin = true

[security]
master_key = "` + key + `"

[storage]
chunk_size = 65536
enable_compression = false
sync_writes = false
`
	if len(drives) > 0 {
		quoted := make([]string, len(drives))
		for i, d := range drives {
			quoted[i] = strconv.Quote(d)
		}
		body += "drives = [" + strings.Join(quoted, ", ") + "]\nparity = 1\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dumpStore(t *testing.T) map[string]string {
	t.Helper()

	it, err := database.LocalStore().NewIteratorWithPrefix(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()

	out := map[string]string{}
	for it.First(); it.Valid(); it.Next() {
		if strings.HasPrefix(string(it.Key()), "\x00mirror:") {
			continue
		}
		out[string(it.Key())] = string(it.Value())
	}
	return out
}

func TestSingleDirectoryStoreMigratesOntoMirroredDrives(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfg := filepath.Join(root, "config.toml")
	drives := []string{filepath.Join(root, "d0"), filepath.Join(root, "d1"), filepath.Join(root, "d2"), filepath.Join(root, "d3")}

	writeMirrorConfig(t, cfg, dataDir, nil)
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	t.Cleanup(func() {
		config.SetStorageDrivesForTest(nil, 0)
		config.SetDriveSetForTest(nil)
		storage.SetChunkStore(nil)
		storage.SetChunkBackend(nil)
		diskspace.ConfigureDrives(nil, 0, 0)
		_ = database.Close()
	})
	if _, err := storage.OpenChunkBackend(); err != nil {
		t.Fatal(err)
	}
	if err := sse.Bootstrap(config.MasterKey()); err != nil {
		t.Fatal(err)
	}

	inline := randBytes(t, 4<<10)
	chunked := randBytes(t, 300<<10)
	putInline(t, "b", "small", inline, nil)
	putInline(t, "b", "large", chunked, nil)
	key, err := auth.CreateS3Key([]string{"read"}, nil)
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "secrets", "admin-token"), []byte(strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	before := dumpStore(t)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	writeMirrorConfig(t, cfg, dataDir, drives)
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig with drives: %v", err)
	}
	if _, err := storage.OpenChunkBackend(); err != nil {
		t.Fatal(err)
	}

	status := database.LocalStore().MirrorStatus()
	if status == nil || status.Live != 3 {
		t.Fatalf("mirror status %+v, want 3 live copies", status)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "store")); !os.IsNotExist(err) {
		t.Fatalf("old store still in place: %v", err)
	}
	if moved, _ := filepath.Glob(filepath.Join(dataDir, "store.migrated-*")); len(moved) != 1 {
		t.Fatalf("old store kept as %v", moved)
	}

	after := dumpStore(t)
	if len(after) != len(before) {
		t.Fatalf("store holds %d keys after the migration, %d before", len(after), len(before))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("key %q changed in the migration", k)
		}
	}

	if got := readObject(t, "b", "small"); !bytes.Equal(got, inline) {
		t.Fatal("inline object differs after the migration")
	}
	if got := readObject(t, "b", "large"); !bytes.Equal(got, chunked) {
		t.Fatal("chunked object differs after the migration")
	}
	if _, err := auth.GetS3Key(key.AccessKeyID); err != nil {
		t.Fatalf("S3 key after the migration: %v", err)
	}

	for _, d := range drives {
		info, err := os.Stat(filepath.Join(d, ".hangar", "secrets", "admin-token"))
		if err != nil {
			t.Fatalf("admin token not on drive %s: %v", d, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("admin token on %s has mode %o", d, info.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "secrets", "admin-token")); err != nil {
		t.Fatalf("data directory copy of the admin token, read by the CLI, is gone: %v", err)
	}

	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("restart after the migration: %v", err)
	}
	if got := readObject(t, "b", "small"); !bytes.Equal(got, inline) {
		t.Fatal("inline object differs after a restart")
	}
}
