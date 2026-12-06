package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
)

func openNodeStore(t *testing.T, dataDir string, kv map[string][]byte) *database.PebbleDB {
	t.Helper()
	db, err := database.NewPebbleDB(filepath.Join(dataDir, "store"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for k, v := range kv {
		if err := db.Put([]byte(k), v); err != nil {
			t.Fatalf("put %s: %v", k, err)
		}
	}
	return db
}

func TestNodeBackupKeepsWhatWasStagedAndRestoresUnderItsCut(t *testing.T) {
	dataDir := t.TempDir()
	db := openNodeStore(t, dataDir, map[string][]byte{"metadata:b/k": []byte("before")})
	chunk := bytes.Repeat([]byte{0x42}, 2048)
	writeChunks(t, filepath.Join(dataDir, "chunks"), map[string][]byte{
		"ab/cd/abcd_s1":    chunk,
		"ab/cd/.abcd.part": []byte("being written"),
	})

	writer := NodeWriter{Layout: Layout{DataDir: dataDir}, Store: func() *database.PebbleDB { return db }}
	staging, err := writer.Stage()
	if err != nil {
		t.Fatalf("stage: %v", err)
	}

	if err := db.Put([]byte("metadata:b/k"), []byte("after")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dataDir, "chunks", "ab", "cd", "abcd_s1")); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "cluster", "node-a")
	report, err := writer.Write(staging, out, "cut-1", "node-a")
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if report.GetChunkFiles() != 1 || report.GetChunkBytes() != int64(len(chunk)) {
		t.Fatalf("report %+v", report)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging left behind: %v", err)
	}

	if _, err := Restore(out, Layout{NodeID: "node-b", DataDir: filepath.Join(t.TempDir(), "b")}); !errors.Is(err, ErrNodeMismatch) {
		t.Fatalf("restore into another node: %v, want %v", err, ErrNodeMismatch)
	}

	restoredDir := filepath.Join(t.TempDir(), "a")
	m, err := Restore(out, Layout{NodeID: "node-a", DataDir: restoredDir})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if m.Cluster == nil || m.Cluster.ID != "cut-1" || m.Cluster.Node != "node-a" {
		t.Fatalf("manifest cluster %+v", m.Cluster)
	}

	got, err := os.ReadFile(filepath.Join(restoredDir, "chunks", "ab", "cd", "abcd_s1"))
	if err != nil || !bytes.Equal(got, chunk) {
		t.Fatalf("restored chunk: %d bytes, %v", len(got), err)
	}
	if _, err := os.Stat(filepath.Join(restoredDir, "chunks", "ab", "cd", ".abcd.part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a chunk being written was backed up: %v", err)
	}

	restored, err := database.NewPebbleDB(filepath.Join(restoredDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if value, err := restored.Get([]byte("metadata:b/k")); err != nil || string(value) != "before" {
		t.Fatalf("restored record %q, %v", value, err)
	}
	if cut, err := restored.Get([]byte("rstate:restore-cut")); err != nil || string(cut) != "cut-1" {
		t.Fatalf("restore cut %q, %v", cut, err)
	}
}

func TestNodeBackupRefusesAnExistingDestination(t *testing.T) {
	dataDir := t.TempDir()
	db := openNodeStore(t, dataDir, nil)
	writer := NodeWriter{Layout: Layout{DataDir: dataDir}, Store: func() *database.PebbleDB { return db }}
	staging, err := writer.Stage()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write(staging, t.TempDir(), "cut", "node"); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("write over an existing directory: %v", err)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging left behind after a failed write: %v", err)
	}
}

func TestDiscardStagedRemovesOnlyInterruptedBackups(t *testing.T) {
	dataDir := t.TempDir()
	for _, dir := range []string{stagingPattern + "123", "store", "chunks"} {
		if err := os.MkdirAll(filepath.Join(dataDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := DiscardStaged(dataDir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || names[0] != "chunks" || names[1] != "store" {
		t.Fatalf("data directory holds %v", names)
	}
}
