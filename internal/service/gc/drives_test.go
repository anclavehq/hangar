package gc

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

const driveSetChunkSize = 512 << 10

func setupDriveSetGC(t *testing.T) []string {
	t.Helper()

	_, drives := testutil.SetupDriveSetServer(t, 4, 1, driveSetChunkSize)
	if _, err := storage.OpenChunkBackend(); err != nil {
		t.Fatalf("OpenChunkBackend: %v", err)
	}
	t.Cleanup(func() {
		storage.SetChunkStore(nil)
		storage.SetChunkBackend(nil)
		diskspace.ConfigureDrives(nil, 0, 0)
	})
	return drives
}

func ingestUnpinned(t *testing.T, body []byte) []string {
	t.Helper()

	ids, _, err := storage.ChunkObject(bytes.NewReader(body), nil)
	if err != nil {
		t.Fatalf("ChunkObject: %v", err)
	}
	storage.UnpinChunks(ids)
	return ids
}

func pieceFilesOf(t *testing.T, drives []string, id string) []string {
	t.Helper()

	var files []string
	for _, drive := range drives {
		err := filepath.WalkDir(drive, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), id+"_") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", drive, err)
		}
	}
	return files
}

func ageFiles(t *testing.T, paths []string, age time.Duration) {
	t.Helper()

	mtime := time.Now().Add(-age)
	for _, p := range paths {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatalf("Chtimes %s: %v", p, err)
		}
	}
}

func TestGarbageCollectionSweepsEveryDriveOfADriveSet(t *testing.T) {
	drives := setupDriveSetGC(t)

	live := ingestUnpinned(t, bytes.Repeat([]byte("live "), driveSetChunkSize/5*2))
	orphan := ingestUnpinned(t, bytes.Repeat([]byte("dead!"), driveSetChunkSize/5*2))
	young := ingestUnpinned(t, bytes.Repeat([]byte("young"), 1000))

	if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: "k", ChunkHashes: live}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}
	for _, id := range append(append([]string{}, live...), orphan...) {
		ageFiles(t, pieceFilesOf(t, drives, id), 2*time.Hour)
	}

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}

	if stats.DeletedChunks != len(orphan) {
		t.Fatalf("deleted chunks = %d, want %d", stats.DeletedChunks, len(orphan))
	}
	if want := len(live) + len(orphan) + len(young); stats.TotalChunks != want {
		t.Fatalf("total chunks = %d, want %d (one per chunk, not per piece)", stats.TotalChunks, want)
	}
	for _, id := range orphan {
		if left := pieceFilesOf(t, drives, id); len(left) != 0 {
			t.Fatalf("orphan chunk %s left pieces %v", id, left)
		}
	}
	for _, id := range append(live, young...) {
		if len(pieceFilesOf(t, drives, id)) == 0 {
			t.Fatalf("chunk %s lost its pieces", id)
		}
	}
}
