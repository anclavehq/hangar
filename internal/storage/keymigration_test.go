package storage

import (
	"errors"
	"testing"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func TestMigrateEscapedObjectKeysFamilies(t *testing.T) {
	testutil.SetupDB(t)

	seedMeta := []*Metadatas{
		{Key: "a%28b%29", ChunkHashes: []string{"h1"}, CreatedAt: 10},
		{Key: "dir/a%20b.txt", ChunkHashes: []string{"h2"}, CreatedAt: 10},
		{Key: "plain.txt", ChunkHashes: []string{"h3"}, CreatedAt: 10},
		{Key: "100%", ChunkHashes: []string{"h4"}, CreatedAt: 10},
	}
	for _, m := range seedMeta {
		if err := StoreMetadataInBucket("bk", m); err != nil {
			t.Fatalf("seed metadata %q: %v", m.Key, err)
		}
	}

	if err := StoreObjectVersion("bk", &Metadatas{Key: "a%28b%29", VersionID: "v1", CreatedAt: 5}); err != nil {
		t.Fatalf("seed version: %v", err)
	}
	if err := StoreMultipartHeader(&MultipartHeader{UploadID: "u1", Bucket: "bk", Key: "m%C3%A9", CreatedAt: 7}); err != nil {
		t.Fatalf("seed mpu: %v", err)
	}
	if err := StoreMultipartPart("bk", "m%C3%A9", "u1", &MultipartPart{PartNumber: 1, ETag: "e1", ChunkHashes: []string{"p1"}}); err != nil {
		t.Fatalf("seed part: %v", err)
	}

	stats, err := MigrateEscapedObjectKeys()
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if stats.Migrated != 5 || stats.Collisions != 0 {
		t.Fatalf("stats = %+v, want 5 migrated, 0 collisions", stats)
	}

	tests := []struct {
		name  string
		key   string
		chunk string
	}{
		{name: "parentheses", key: "a(b)", chunk: "h1"},
		{name: "space", key: "dir/a b.txt", chunk: "h2"},
		{name: "plain unchanged", key: "plain.txt", chunk: "h3"},
		{name: "undecodable unchanged", key: "100%", chunk: "h4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := GetMetadataFromBucket("bk", tc.key)
			if err != nil {
				t.Fatalf("get %q: %v", tc.key, err)
			}
			if m.Key != tc.key || len(m.ChunkHashes) != 1 || m.ChunkHashes[0] != tc.chunk {
				t.Fatalf("metadata = %+v, want key %q chunk %q", m, tc.key, tc.chunk)
			}
		})
	}

	if _, err := GetMetadataFromBucket("bk", "a%28b%29"); !errors.Is(err, ErrMetadataNotFound) {
		t.Fatalf("escaped metadata still present: err=%v", err)
	}

	v, err := GetObjectVersion("bk", "a(b)", "v1")
	if err != nil || v.Key != "a(b)" {
		t.Fatalf("version = %+v err=%v", v, err)
	}

	h, err := GetMultipartHeader("bk", "mé", "u1")
	if err != nil || h.Key != "mé" {
		t.Fatalf("mpu header = %+v err=%v", h, err)
	}

	p, err := GetMultipartPart("bk", "mé", "u1", 1)
	if err != nil || p.ETag != "e1" {
		t.Fatalf("mpu part = %+v err=%v", p, err)
	}

	assertNoKeyDecodeTargets(t)
}

func TestMigrateEscapedObjectKeysCollisionKeepsNewest(t *testing.T) {
	tests := []struct {
		name      string
		escapedAt int64
		decodedAt int64
		wantChunk string
	}{
		{name: "escaped newer wins", escapedAt: 20, decodedAt: 10, wantChunk: "escaped"},
		{name: "decoded newer wins", escapedAt: 10, decodedAt: 20, wantChunk: "decoded"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)

			if err := StoreMetadataInBucket("bk", &Metadatas{Key: "k%28", ChunkHashes: []string{"escaped"}, CreatedAt: tc.escapedAt}); err != nil {
				t.Fatalf("seed escaped: %v", err)
			}
			if err := StoreMetadataInBucket("bk", &Metadatas{Key: "k(", ChunkHashes: []string{"decoded"}, CreatedAt: tc.decodedAt}); err != nil {
				t.Fatalf("seed decoded: %v", err)
			}

			stats, err := MigrateEscapedObjectKeys()
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if stats.Collisions != 1 {
				t.Fatalf("collisions = %d, want 1", stats.Collisions)
			}

			m, err := GetMetadataFromBucket("bk", "k(")
			if err != nil {
				t.Fatalf("get decoded: %v", err)
			}
			if m.ChunkHashes[0] != tc.wantChunk || m.Key != "k(" {
				t.Fatalf("kept %+v, want chunk %q", m, tc.wantChunk)
			}

			if _, err := GetMetadataFromBucket("bk", "k%28"); !errors.Is(err, ErrMetadataNotFound) {
				t.Fatalf("escaped record still present: err=%v", err)
			}
		})
	}
}

func TestMigrateEscapedObjectKeysResumesAfterCrash(t *testing.T) {
	testutil.SetupDB(t)
	db := database.LocalStore()

	if err := StoreMetadataInBucket("bk", &Metadatas{Key: "x%41", ChunkHashes: []string{"migrated"}, CreatedAt: 1}); err != nil {
		t.Fatalf("seed migrated target: %v", err)
	}
	if err := db.Put(keyDecodeTargetMarker([]byte(metadataPrefix+"bk/x%41")), []byte{1}); err != nil {
		t.Fatalf("seed progress marker: %v", err)
	}
	if err := StoreMetadataInBucket("bk", &Metadatas{Key: "y%28", ChunkHashes: []string{"pending"}, CreatedAt: 1}); err != nil {
		t.Fatalf("seed pending source: %v", err)
	}

	for run := range 2 {
		if _, err := MigrateEscapedObjectKeys(); err != nil {
			t.Fatalf("migrate run %d: %v", run, err)
		}
	}

	if m, err := GetMetadataFromBucket("bk", "x%41"); err != nil || m.ChunkHashes[0] != "migrated" {
		t.Fatalf("already migrated record was decoded twice: %+v err=%v", m, err)
	}
	if _, err := GetMetadataFromBucket("bk", "xA"); !errors.Is(err, ErrMetadataNotFound) {
		t.Fatalf("double-decoded record created: err=%v", err)
	}
	if m, err := GetMetadataFromBucket("bk", "y("); err != nil || m.ChunkHashes[0] != "pending" {
		t.Fatalf("pending record not migrated: %+v err=%v", m, err)
	}

	if err := StoreMetadataInBucket("bk", &Metadatas{Key: "z%28", CreatedAt: 1}); err != nil {
		t.Fatalf("seed post-migration key: %v", err)
	}
	if stats, err := MigrateEscapedObjectKeys(); err != nil || stats.Migrated != 0 {
		t.Fatalf("migration ran again after completion: stats=%+v err=%v", stats, err)
	}
	if _, err := GetMetadataFromBucket("bk", "z%28"); err != nil {
		t.Fatalf("post-migration literal key rewritten: %v", err)
	}

	assertNoKeyDecodeTargets(t)
}

func assertNoKeyDecodeTargets(t *testing.T) {
	t.Helper()

	it, err := database.LocalStore().NewIteratorWithPrefix([]byte(keyDecodeTargetPrefix))
	if err != nil {
		t.Fatalf("iterator: %v", err)
	}
	defer it.Close()

	if it.First() {
		t.Fatalf("progress marker %q left after migration", it.Key())
	}
}
