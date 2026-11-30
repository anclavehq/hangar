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

	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

const driveSetChunkSize = 512 << 10

func setupDriveSetScrub(t *testing.T, n, parity int) []string {
	t.Helper()

	_, drives := testutil.SetupDriveSetServer(t, n, parity, driveSetChunkSize)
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
	drives := setupDriveSetScrub(t, 5, 2)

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

func TestScrubLeavesAChunkWithOfflinePiecesUntilItsDrivesReturn(t *testing.T) {
	drives := setupDriveSetScrub(t, 6, 2)
	set := storage.ActiveChunkBackend().(*storage.LocalECChunkStore).DriveSet()

	id := storeObject(t, "rotted", bytes.Repeat([]byte("x"), driveSetChunkSize))[0]
	files := shardFiles(t, drives, id)
	rotted := files[0]
	if err := os.WriteFile(rotted, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}

	var parked []string
	for _, drive := range drives {
		if len(parked) == 2 {
			break
		}
		if strings.HasPrefix(rotted, drive+string(filepath.Separator)) {
			continue
		}
		if err := os.Rename(drive, drive+".away"); err != nil {
			t.Fatal(err)
		}
		parked = append(parked, drive)
	}
	set.Probe()

	stats, err := Run(Opts{Context: context.Background()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stats.Quarantined != 0 {
		t.Fatalf("stats = %+v, want nothing quarantined while drives are offline", stats)
	}

	for _, drive := range parked {
		if err := os.Rename(drive+".away", drive); err != nil {
			t.Fatal(err)
		}
	}
	set.Probe()

	stats, err = Run(Opts{Context: context.Background()})
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if stats.Repaired != 1 || stats.Quarantined != 0 {
		t.Fatalf("second run = %+v, want the chunk repaired", stats)
	}
	if got := shardFiles(t, drives, id); len(got) != 6 {
		t.Fatalf("chunk has %d shards after repair, want 6", len(got))
	}
}
