package scrub

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sowahq/hangar/internal/service/diskspace"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/internal/testutil"
)

const driveSetChunkSize = 512 << 10

func setupDriveSetScrub(t *testing.T) []string {
	t.Helper()

	_, drives := testutil.SetupDriveSetServer(t, 5, 2, driveSetChunkSize)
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

func shardFiles(t *testing.T, drives []string, id string) []string {
	t.Helper()

	var files []string
	for _, drive := range drives {
		err := filepath.WalkDir(filepath.Join(drive, "chunks"), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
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
	sort.Strings(files)
	return files
}

func storeObject(t *testing.T, key string, body []byte) []string {
	t.Helper()

	ids, _, err := storage.ChunkObject(bytes.NewReader(body), nil)
	if err != nil {
		t.Fatalf("ChunkObject: %v", err)
	}
	storage.UnpinChunks(ids)
	if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: key, ChunkHashes: ids}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}
	return ids
}

func TestScrubRepairsDriveSetShardsAndQuarantinesTheLost(t *testing.T) {
	drives := setupDriveSetScrub(t)

	repairable := storeObject(t, "repairable", bytes.Repeat([]byte("r"), driveSetChunkSize))[0]
	lost := storeObject(t, "lost", bytes.Repeat([]byte("l"), driveSetChunkSize))[0]
	healthy := storeObject(t, "healthy", bytes.Repeat([]byte("h"), driveSetChunkSize))[0]

	original := shardFiles(t, drives, repairable)
	if err := os.Remove(original[0]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original[1], []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range shardFiles(t, drives, lost)[:3] {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := Run(Opts{Context: context.Background()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if stats.TotalChunks != 3 || stats.Corrupted != 2 || stats.Repaired != 1 || stats.Quarantined != 1 {
		t.Fatalf("stats = %+v, want 3 chunks, 2 damaged, 1 repaired, 1 quarantined", stats)
	}
	if stats.MissingFiles != 1 {
		t.Fatalf("missing files = %d, want 1 for the quarantined chunk", stats.MissingFiles)
	}
	if got := shardFiles(t, drives, repairable); len(got) != 5 {
		t.Fatalf("repaired chunk has %d shards, want 5", len(got))
	}
	if got := shardFiles(t, drives, healthy); len(got) != 5 {
		t.Fatalf("healthy chunk has %d shards, want 5", len(got))
	}

	again, err := Run(Opts{Context: context.Background(), DryRun: true})
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if again.Corrupted != 0 || again.TotalChunks != 2 {
		t.Fatalf("second run = %+v, want 2 clean chunks", again)
	}
}
