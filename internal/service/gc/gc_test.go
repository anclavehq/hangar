package gc

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func writeChunkFile(t *testing.T, hash string, age time.Duration) string {
	t.Helper()
	return writeAgedFile(t, config.ChunkHashToPath(hash), age)
}

func writeAgedFile(t *testing.T, path string, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte("data"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	return path
}

func writeTmpFile(t *testing.T, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(config.ChunksPath(), "ab", "cd")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("partial"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	return path
}

func disableClusterMode(t *testing.T, dir string) {
	t.Helper()
	cfg := filepath.Join(dir, "standalone.toml")
	if err := os.WriteFile(cfg, []byte("[cluster]\nenabled = false\n"), 0644); err != nil {
		t.Fatalf("write standalone config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig standalone: %v", err)
	}
	if db := database.LocalStore(); db != nil {
		if err := db.Close(); err != nil {
			t.Fatalf("close standalone db: %v", err)
		}
	}
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("Stat(%s): %v", path, err)
	return false
}

func TestRunGarbageCollectionRemovesOrphanPastGrace(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899"
	path := writeChunkFile(t, hash, 2*time.Hour)

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if stats.TotalChunks != 1 {
		t.Errorf("TotalChunks: got=%d want=1", stats.TotalChunks)
	}
	if stats.DeletedChunks != 1 {
		t.Errorf("DeletedChunks: got=%d want=1", stats.DeletedChunks)
	}
	if fileExists(t, path) {
		t.Error("orphan chunk past grace not removed")
	}
}

func TestRunGarbageCollectionKeepsReferencedChunk(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "11223344556677889900aabbccddeeff11223344556677889900aabbccddeeff"
	path := writeChunkFile(t, hash, 2*time.Hour)
	if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: "k", ChunkHashes: []string{hash}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if stats.DeletedChunks != 0 {
		t.Errorf("DeletedChunks: got=%d want=0", stats.DeletedChunks)
	}
	if !fileExists(t, path) {
		t.Error("referenced chunk removed")
	}
}

func TestRunGarbageCollectionKeepsYoungOrphan(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	path := writeChunkFile(t, hash, 30*time.Minute)

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if stats.DeletedChunks != 0 {
		t.Errorf("DeletedChunks: got=%d want=0", stats.DeletedChunks)
	}
	if !fileExists(t, path) {
		t.Error("young orphan within grace removed")
	}
}

func TestRunGarbageCollectionDryRunDeletesNothing(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "0011223344556677889900aabbccddeeff0011223344556677889900aabbccdd"
	path := writeChunkFile(t, hash, 2*time.Hour)

	stats, err := RunGarbageCollection(context.Background(), true)
	if err != nil {
		t.Fatalf("RunGarbageCollection dryRun: %v", err)
	}
	if stats.OrphanChunks != 1 {
		t.Errorf("OrphanChunks: got=%d want=1", stats.OrphanChunks)
	}
	if stats.DeletedChunks != 0 {
		t.Errorf("DeletedChunks dryRun: got=%d want=0", stats.DeletedChunks)
	}
	if !fileExists(t, path) {
		t.Error("dryRun removed orphan")
	}
}

func TestRunGarbageCollectionSkipsPendingChunk(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "deadbeefcafebabe1234567890abcdefdeadbeefcafebabe1234567890abcdef"
	path := writeChunkFile(t, hash, 2*time.Hour)

	storage.PinChunk(hash)
	defer storage.UnpinChunks([]string{hash})

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}

	if stats.DeletedChunks != 0 {
		t.Errorf("DeletedChunks: got=%d want=0 (pending chunk should be skipped)", stats.DeletedChunks)
	}

	if !fileExists(t, path) {
		t.Error("pending chunk was removed by GC")
	}
}

func TestRunGarbageCollectionReclaimsStaleTmpFile(t *testing.T) {
	testutil.SetupServer(t)

	tmpPath := writeTmpFile(t, ".chunk-stale.tmp", 2*time.Hour)
	youngPath := writeTmpFile(t, ".chunk-fresh.tmp", 5*time.Minute)

	if _, err := RunGarbageCollection(context.Background(), false); err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if fileExists(t, tmpPath) {
		t.Error("stale .tmp past grace not reclaimed")
	}
	if !fileExists(t, youngPath) {
		t.Error("fresh .tmp within grace was reclaimed")
	}
}

func TestRunGarbageCollectionLiveSources(t *testing.T) {
	const hash = "5555666677778888999900001111222233334444555566667777888899990000"

	tests := []struct {
		name  string
		store func(t *testing.T)
	}{
		{
			name: "version record",
			store: func(t *testing.T) {
				if err := storage.StoreObjectVersion("b", &storage.Metadatas{Key: "k", VersionID: "v1", ChunkHashes: []string{hash}}); err != nil {
					t.Fatalf("StoreObjectVersion: %v", err)
				}
			},
		},
		{
			name: "multipart part record",
			store: func(t *testing.T) {
				if err := storage.StoreMultipartPart("b", "k", "u1", &storage.MultipartPart{PartNumber: 1, ChunkHashes: []string{hash}}); err != nil {
					t.Fatalf("StoreMultipartPart: %v", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			path := writeChunkFile(t, hash, 2*time.Hour)
			tt.store(t)

			if _, err := RunGarbageCollection(context.Background(), false); err != nil {
				t.Fatalf("RunGarbageCollection: %v", err)
			}
			if !fileExists(t, path) {
				t.Errorf("chunk referenced by a %s was removed", tt.name)
			}
		})
	}
}

func TestRunGarbageCollectionHandlesShardFiles(t *testing.T) {
	testutil.SetupServer(t)

	const liveHash = "aaaa000000000000000000000000000000000000000000000000000000000001"
	const deadHash = "bbbb000000000000000000000000000000000000000000000000000000000002"
	livePath := writeAgedFile(t, config.ChunkHashToPath(liveHash)+"_s1", 2*time.Hour)
	deadPath := writeAgedFile(t, config.ChunkHashToPath(deadHash)+"_s0", 2*time.Hour)
	if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: "k", ChunkHashes: []string{liveHash}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}

	if _, err := RunGarbageCollection(context.Background(), false); err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if !fileExists(t, livePath) {
		t.Error("shard of a live chunk was removed")
	}
	if fileExists(t, deadPath) {
		t.Error("shard of an orphan chunk was kept")
	}
}

func TestRunGarbageCollectionHandlesV3ChunkIDs(t *testing.T) {
	const (
		liveBase  = "11112222333344440000000000000400.v3"
		liveProbe = "11112222333344440000000000000400-1.v3"
		deadBase  = "55556666777788880000000000000400.v3"
		deadProbe = "55556666777788880000000000000400-2.v3"
	)

	tests := []struct {
		name     string
		file     string
		wantKept bool
	}{
		{name: "live base", file: liveBase, wantKept: true},
		{name: "live collision probe", file: liveProbe, wantKept: true},
		{name: "live probe shard", file: liveProbe + "_s3", wantKept: true},
		{name: "unreferenced probe of a live base", file: "11112222333344440000000000000400-2.v3"},
		{name: "dead base", file: deadBase},
		{name: "dead collision probe", file: deadProbe},
		{name: "dead base shard", file: deadBase + "_s0"},
	}

	testutil.SetupServer(t)

	paths := make(map[string]string, len(tests))
	for _, tc := range tests {
		paths[tc.name] = writeAgedFile(t, config.ChunkHashToPath(tc.file), 2*time.Hour)
	}
	if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: "k", ChunkHashes: []string{liveBase, liveProbe}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}

	if _, err := RunGarbageCollection(context.Background(), false); err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if kept := fileExists(t, paths[tc.name]); kept != tc.wantKept {
				t.Fatalf("kept=%v want %v", kept, tc.wantKept)
			}
		})
	}
}

func TestRunGarbageCollectionFailsClosedOnCorruptRecord(t *testing.T) {
	testutil.SetupServer(t)

	const hash = "cccc000000000000000000000000000000000000000000000000000000000003"
	path := writeChunkFile(t, hash, 2*time.Hour)
	if err := database.LocalStore().Put([]byte("metadata:b/broken"), []byte("{not json")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if _, err := RunGarbageCollection(context.Background(), false); err == nil {
		t.Fatal("RunGarbageCollection succeeded with an undecodable record, want error")
	}
	if !fileExists(t, path) {
		t.Error("chunk removed although the live set could not be built")
	}
}

func enableClusterMode(t *testing.T) {
	t.Helper()

	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.toml")
	contents := []byte(`data_directory = "` + tmp + `"

[api]
bind_addr = ":0"

[storage]
chunk_size = 1024

[gc]
interval = "24h"

[cluster]
enabled = true
node_id = "gc-test"
bind_addr = "127.0.0.1:0"
shared_secret_b64 = "` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `"
`)
	if err := os.WriteFile(cfg, contents, 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}
	t.Cleanup(func() { disableClusterMode(t, tmp) })
	t.Cleanup(func() {
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
}

func TestClusterModeRunsTheClusterCollectionInsteadOfTheLocalSweep(t *testing.T) {
	enableClusterMode(t)

	const hash = "dddd000000000000000000000000000000000000000000000000000000000004"
	path := writeChunkFile(t, hash, 2*time.Hour)

	if _, err := RunGarbageCollection(context.Background(), false); err == nil {
		t.Fatal("cluster mode without a cluster collector ran a collection")
	}

	calls := 0
	SetClusterCollector(func(context.Context, bool) (storage.ChunkSweepStats, error) {
		calls++
		return storage.ChunkSweepStats{Total: 3, Deleted: 1, Freed: 7}, nil
	})
	t.Cleanup(func() { SetClusterCollector(nil) })

	stats, err := RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	if calls != 1 || stats.TotalChunks != 3 || stats.DeletedChunks != 1 || stats.FreedSpace != 7 {
		t.Fatalf("stats = %+v after %d collector calls, want the cluster collector's", stats, calls)
	}
	if !fileExists(t, path) {
		t.Error("cluster mode ran the local sweep, which sees only this node's records")
	}
}

func TestStartScheduledGCSweepsTempsAndSurvivesBadInterval(t *testing.T) {
	tests := []struct {
		name     string
		cluster  bool
		interval config.Duration
	}{
		{name: "standalone with zero interval", interval: 0},
		{name: "cluster mode with negative interval", cluster: true, interval: config.Duration(-3 * time.Hour)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cluster {
				enableClusterMode(t)
			} else {
				testutil.SetupServer(t)
			}

			cfg := config.ServerConfig()
			prev := cfg.GC.Interval
			cfg.GC.Interval = tc.interval
			t.Cleanup(func() { cfg.GC.Interval = prev })

			stale := writeTmpFile(t, ".chunk-crash.tmp", 2*time.Hour)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			done := make(chan struct{})
			go StartScheduledGC(ctx, done)

			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("StartScheduledGC kept running with a non-positive interval")
			}

			if fileExists(t, stale) {
				t.Error("startup sweep left a stale chunk temp behind")
			}
		})
	}
}

func TestRunGarbageCollectionStopsOnCanceledContext(t *testing.T) {
	testutil.SetupServer(t)

	for i := 0; i < 2000; i++ {
		if err := storage.StoreMetadataInBucket("b", &storage.Metadatas{Key: fmt.Sprintf("k%05d", i), ChunkHashes: []string{fmt.Sprintf("%064x", i)}}); err != nil {
			t.Fatalf("StoreMetadataInBucket: %v", err)
		}
	}
	orphan := writeChunkFile(t, "eeee000000000000000000000000000000000000000000000000000000000001", 2*time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := RunGarbageCollection(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunGarbageCollection err=%v want context.Canceled", err)
	}
	if !fileExists(t, orphan) {
		t.Error("canceled collection still deleted chunks")
	}
}
