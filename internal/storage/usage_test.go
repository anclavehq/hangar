package storage

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

var usageTestBuckets = []string{"ua", "ub", "uab"}

func setupUsageDB(t *testing.T) *database.PebbleDB {
	t.Helper()
	testutil.SetupDB(t)
	if err := BackfillUsageCounters(); err != nil {
		t.Fatalf("backfill on empty store: %v", err)
	}
	return database.LocalStore()
}

func assertUsageMatchesScan(t *testing.T, db *database.PebbleDB, buckets []string) {
	t.Helper()
	for _, b := range buckets {
		counted, err := readUsageCounters(db, b)
		if err != nil {
			t.Fatalf("read counters of %s: %v", b, err)
		}
		scanned, err := scanBucketUsage(db, b)
		if err != nil {
			t.Fatalf("scan %s: %v", b, err)
		}
		if counted != scanned {
			t.Fatalf("bucket %s: counters %+v, full scan %+v", b, counted, scanned)
		}
	}
}

type usageOp func(rng *rand.Rand, bucket, key string) error

func usageOps() map[string]usageOp {
	object := func(rng *rand.Rand, key string) *Metadatas {
		return &Metadatas{Key: key, Size: rng.Int64N(1 << 20), ChunkHashes: []string{"h"}, CreatedAt: rng.Int64()}
	}

	return map[string]usageOp{
		"commit unversioned": func(rng *rand.Rand, bucket, key string) error {
			if err := CommitObject(ObjectCommit{Bucket: bucket, Current: object(rng, key)}); err != nil {
				return fmt.Errorf("commit: %w", err)
			}
			return nil
		},
		"commit versioned with archive": func(rng *rand.Rand, bucket, key string) error {
			current := object(rng, key)
			current.VersionID = fmt.Sprintf("v%d", rng.Int())
			archived := object(rng, key)
			archived.VersionID = "null"
			if err := CommitObject(ObjectCommit{Bucket: bucket, Current: current, ArchiveVersions: []*Metadatas{archived}}); err != nil {
				return fmt.Errorf("commit versioned: %w", err)
			}
			return nil
		},
		"commit delete marker": func(rng *rand.Rand, bucket, key string) error {
			marker := &Metadatas{Key: key, VersionID: fmt.Sprintf("m%d", rng.Int()), IsDeleteMarker: true}
			if err := CommitObject(ObjectCommit{Bucket: bucket, Current: marker}); err != nil {
				return fmt.Errorf("commit marker: %w", err)
			}
			return nil
		},
		"commit multipart completion": func(rng *rand.Rand, bucket, key string) error {
			uploadID := fmt.Sprintf("u%d", rng.Int())
			if err := StoreMultipartHeader(&MultipartHeader{UploadID: uploadID, Bucket: bucket, Key: key}); err != nil {
				return fmt.Errorf("store upload: %w", err)
			}
			if err := StoreMultipartPart(bucket, key, uploadID, &MultipartPart{PartNumber: 1, Size: 10}); err != nil {
				return fmt.Errorf("store part: %w", err)
			}
			commit := ObjectCommit{Bucket: bucket, Current: object(rng, key), CompletedUpload: &UploadRef{Key: key, UploadID: uploadID}}
			if err := CommitObject(commit); err != nil {
				return fmt.Errorf("complete: %w", err)
			}
			return nil
		},
		"store pointer": func(rng *rand.Rand, bucket, key string) error {
			if err := StoreMetadataInBucket(bucket, object(rng, key)); err != nil {
				return fmt.Errorf("store: %w", err)
			}
			return nil
		},
		"delete pointer": func(rng *rand.Rand, bucket, key string) error {
			if _, err := DeleteMetadataFromBucket(bucket, key); err != nil && !errors.Is(err, pebble.ErrNotFound) {
				return fmt.Errorf("delete: %w", err)
			}
			return nil
		},
		"promote version": func(rng *rand.Rand, bucket, key string) error {
			promoted := object(rng, key)
			promoted.VersionID = fmt.Sprintf("p%d", rng.Int())
			if err := RemoveObjectVersion(VersionRemoval{Bucket: bucket, Key: key, VersionID: "gone", Promote: promoted}); err != nil {
				return fmt.Errorf("promote: %w", err)
			}
			return nil
		},
		"drop current": func(rng *rand.Rand, bucket, key string) error {
			if err := RemoveObjectVersion(VersionRemoval{Bucket: bucket, Key: key, VersionID: "gone", DropCurrent: true}); err != nil {
				return fmt.Errorf("drop: %w", err)
			}
			return nil
		},
		"remove archived version only": func(rng *rand.Rand, bucket, key string) error {
			if err := RemoveObjectVersion(VersionRemoval{Bucket: bucket, Key: key, VersionID: "null"}); err != nil {
				return fmt.Errorf("remove version: %w", err)
			}
			return nil
		},
		"delete bucket pointers": func(rng *rand.Rand, bucket, key string) error {
			if err := DeleteBucketPointers(bucket, []string{key, key + "-sibling"}); err != nil {
				return fmt.Errorf("delete bucket pointers: %w", err)
			}
			return nil
		},
	}
}

func TestUsageCountersMatchScanAfterRandomOperations(t *testing.T) {
	ops := usageOps()
	names := make([]string, 0, len(ops))
	for name := range ops {
		names = append(names, name)
	}

	tests := []struct {
		name  string
		seed  uint64
		steps int
		keys  int
	}{
		{name: "few keys many overwrites", seed: 1, steps: 400, keys: 4},
		{name: "many keys", seed: 2, steps: 600, keys: 200},
		{name: "nested keys", seed: 3, steps: 300, keys: 30},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := setupUsageDB(t)
			rng := rand.New(rand.NewPCG(tc.seed, tc.seed))

			for step := range tc.steps {
				name := names[rng.IntN(len(names))]
				bucket := usageTestBuckets[rng.IntN(len(usageTestBuckets))]
				key := fmt.Sprintf("dir%d/obj-%d", rng.IntN(3), rng.IntN(tc.keys))

				if err := ops[name](rng, bucket, key); err != nil {
					t.Fatalf("step %d %s on %s/%s: %v", step, name, bucket, key, err)
				}

				if step%25 == 0 {
					assertUsageMatchesScan(t, db, usageTestBuckets)
				}
			}
			assertUsageMatchesScan(t, db, usageTestBuckets)
		})
	}
}

func TestUsageCountersUnderConcurrentWriters(t *testing.T) {
	db := setupUsageDB(t)
	ops := usageOps()
	names := []string{"commit unversioned", "commit delete marker", "store pointer", "delete pointer", "drop current", "promote version"}

	const writers = 8
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(w), 7))
			for range 150 {
				key := fmt.Sprintf("hot-%d", rng.IntN(6))
				if err := ops[names[rng.IntN(len(names))]](rng, "ua", key); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	assertUsageMatchesScan(t, db, []string{"ua"})
}

func TestUsageCountersSurviveCrashBetweenOperations(t *testing.T) {
	db := setupUsageDB(t)
	ops := usageOps()
	names := []string{"commit unversioned", "commit versioned with archive", "commit multipart completion", "store pointer", "delete pointer", "drop current"}
	checkpoints := t.TempDir()

	stop := make(chan struct{})
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(w), 11))
			for {
				select {
				case <-stop:
					return
				default:
				}
				key := fmt.Sprintf("k-%d", rng.IntN(20))
				if err := ops[names[rng.IntN(len(names))]](rng, usageTestBuckets[rng.IntN(len(usageTestBuckets))], key); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	var crashed []string
	for i := range 6 {
		dir := filepath.Join(checkpoints, fmt.Sprintf("crash-%d", i))
		if err := db.Checkpoint(dir); err != nil {
			t.Fatalf("checkpoint: %v", err)
		}
		crashed = append(crashed, dir)
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	for _, dir := range crashed {
		recovered, err := database.NewPebbleDBWithSync(dir, false)
		if err != nil {
			t.Fatalf("reopen %s: %v", dir, err)
		}
		assertUsageMatchesScan(t, recovered, usageTestBuckets)
		if err := recovered.Close(); err != nil {
			t.Fatalf("close %s: %v", dir, err)
		}
	}
}

func TestBackfillUsageCounters(t *testing.T) {
	legacy := []struct {
		bucket string
		meta   *Metadatas
	}{
		{bucket: "ua", meta: &Metadatas{Key: "a", Size: 10}},
		{bucket: "ua", meta: &Metadatas{Key: "dir/b", Size: 32}},
		{bucket: "ua", meta: &Metadatas{Key: "marker", VersionID: "m1", IsDeleteMarker: true}},
		{bucket: "ub", meta: &Metadatas{Key: "c", Size: 7}},
		{bucket: "uab", meta: &Metadatas{Key: "d", Size: 1}},
	}

	tests := []struct {
		name  string
		setup func(t *testing.T, db *database.PebbleDB)
		runs  int
	}{
		{name: "legacy data without counters", runs: 1},
		{name: "rerun is a no-op", runs: 2},
		{name: "stale counters from an interrupted run are replaced", runs: 1, setup: func(t *testing.T, db *database.PebbleDB) {
			if err := db.Put(usageShardKey("ua", 3), encodeUsage(BucketUsage{Bytes: 999, Objects: 9})); err != nil {
				t.Fatalf("seed stale counter: %v", err)
			}
			if err := db.Put(usageShardKey("gone", 0), encodeUsage(BucketUsage{Bytes: 5, Objects: 1})); err != nil {
				t.Fatalf("seed stale counter: %v", err)
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			db := database.LocalStore()

			for _, l := range legacy {
				if err := db.Put(LocalMetadataStore{}.key(l.bucket, l.meta.Key), encodeMetadata(l.meta)); err != nil {
					t.Fatalf("seed legacy pointer: %v", err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, db)
			}

			scanned, err := ReadBucketUsage("ua")
			if err != nil {
				t.Fatalf("usage before backfill: %v", err)
			}
			if scanned != (BucketUsage{Bytes: 42, Objects: 3}) {
				t.Fatalf("usage before backfill = %+v, want the full scan", scanned)
			}

			for range tc.runs {
				if err := BackfillUsageCounters(); err != nil {
					t.Fatalf("backfill: %v", err)
				}
			}

			assertUsageMatchesScan(t, db, append(usageTestBuckets, "gone"))

			if err := CommitObject(ObjectCommit{Bucket: "ua", Current: &Metadatas{Key: "a", Size: 100}}); err != nil {
				t.Fatalf("overwrite after backfill: %v", err)
			}
			got, err := ReadBucketUsage("ua")
			if err != nil {
				t.Fatalf("usage after overwrite: %v", err)
			}
			if got != (BucketUsage{Bytes: 132, Objects: 3}) {
				t.Fatalf("usage after overwrite = %+v, want {132 3}", got)
			}
		})
	}
}

func TestDeleteBucketPointersClearsCounters(t *testing.T) {
	db := setupUsageDB(t)

	var keys []string
	for i := range 40 {
		key := fmt.Sprintf("obj-%d", i)
		keys = append(keys, key)
		if err := CommitObject(ObjectCommit{Bucket: "ua", Current: &Metadatas{Key: key, Size: int64(i)}}); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	if err := DeleteBucketPointers("ua", keys); err != nil {
		t.Fatalf("delete: %v", err)
	}

	it, err := db.NewIteratorWithPrefix(usageBucketPrefix("ua"))
	if err != nil {
		t.Fatalf("iterate: %v", err)
	}
	defer it.Close()
	for it.First(); it.Valid(); it.Next() {
		t.Fatalf("usage counter %q left after deleting every object", it.Key())
	}
}
