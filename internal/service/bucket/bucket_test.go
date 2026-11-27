package bucket

import (
	"encoding/hex"
	"testing"

	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/internal/testutil"
)

func testChunkHash(tag string) string {
	sum := blake3.Sum256([]byte(tag))
	return hex.EncodeToString(sum[:])
}

func liveChunkSet(t *testing.T) *storage.LiveChunkSet {
	t.Helper()
	live, err := storage.BuildLiveChunkSet()
	if err != nil {
		t.Fatalf("BuildLiveChunkSet: %v", err)
	}
	return live
}

func TestDeleteBucketForceReleasesEveryChunkReference(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "mybucket"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	current := testChunkHash("current")
	archived := testChunkHash("archived")
	part := testChunkHash("part")

	if err := storage.StoreMetadataInBucket("mybucket", &storage.Metadatas{Key: "obj", ChunkHashes: []string{current}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}
	if err := storage.StoreObjectVersion("mybucket", &storage.Metadatas{Key: "obj", VersionID: "v1", ChunkHashes: []string{archived}}); err != nil {
		t.Fatalf("StoreObjectVersion: %v", err)
	}
	if err := storage.StoreMultipartHeader(&storage.MultipartHeader{UploadID: "u1", Bucket: "mybucket", Key: "mpu"}); err != nil {
		t.Fatalf("StoreMultipartHeader: %v", err)
	}
	if err := storage.StoreMultipartPart("mybucket", "mpu", "u1", &storage.MultipartPart{PartNumber: 1, ChunkHashes: []string{part}}); err != nil {
		t.Fatalf("StoreMultipartPart: %v", err)
	}

	if err := DeleteBucket(&DeleteBucketRequest{Name: "mybucket", Force: true}); err != nil {
		t.Fatalf("DeleteBucket force=true: %v", err)
	}

	live := liveChunkSet(t)
	for _, h := range []string{current, archived, part} {
		if live.MayContain(h) {
			t.Errorf("chunk %s still live after force-delete", h)
		}
	}
}

func TestDeleteBucketEmptyDoesNotTouchOtherBucket(t *testing.T) {
	testutil.SetupDB(t)

	for _, name := range []string{"alpha", "beta"} {
		if _, err := CreateBucket(&CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("CreateBucket(%s): %v", name, err)
		}
	}

	keep := []string{testChunkHash("keep1"), testChunkHash("keep2")}
	if err := storage.StoreMetadataInBucket("beta", &storage.Metadatas{Key: "obj", ChunkHashes: keep}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}

	if err := DeleteBucket(&DeleteBucketRequest{Name: "alpha"}); err != nil {
		t.Fatalf("DeleteBucket(alpha): %v", err)
	}

	live := liveChunkSet(t)
	for _, h := range keep {
		if !live.MayContain(h) {
			t.Errorf("chunk %s dropped while deleting unrelated bucket", h)
		}
	}
}

func TestDeleteBucketNonEmptyWithoutForceRefuses(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "mybucket"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	h := testChunkHash("h1")
	if err := storage.StoreMetadataInBucket("mybucket", &storage.Metadatas{Key: "obj", ChunkHashes: []string{h}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}

	if err := DeleteBucket(&DeleteBucketRequest{Name: "mybucket", Force: false}); err == nil {
		t.Fatal("DeleteBucket without force succeeded on non-empty bucket, want error")
	}

	if !liveChunkSet(t).MayContain(h) {
		t.Error("chunk dropped despite refused delete")
	}
}
