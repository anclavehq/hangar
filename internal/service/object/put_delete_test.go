package object

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestPutObjectChunksSurviveGC(t *testing.T) {
	testutil.SetupServer(t)

	body := chunkedBody("A")
	resp, err := PutObject(&PutObjectRequest{
		Bucket: "b",
		Key:    "obj",
		Body:   bytes.NewReader(body),
	})
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if resp.Size != int64(len(body)) {
		t.Errorf("Size: got=%d want=%d", resp.Size, len(body))
	}

	if stats := collectGarbage(t); stats.DeletedChunks != 0 {
		t.Errorf("DeletedChunks: got=%d want=0", stats.DeletedChunks)
	}
	if got := readObject(t, "b", "obj"); !bytes.Equal(got, body) {
		t.Fatalf("content mismatch after GC: got %d bytes want %d", len(got), len(body))
	}
}

func TestDeleteObjectReleasesChunksToGC(t *testing.T) {
	testutil.SetupServer(t)

	body := chunkedBody("B-unique-delete-payload")
	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader(body)}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	meta, err := storage.GetMetadataFromBucket("b", "obj")
	if err != nil {
		t.Fatalf("GetMetadataFromBucket: %v", err)
	}

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "obj"}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}

	collectGarbage(t)
	for _, h := range meta.ChunkHashes {
		if chunkFileExists(t, h) {
			t.Errorf("chunk %s kept after DELETE and GC", h)
		}
	}
}

func TestDeleteObjectMissingReturnsErrObjectNotFound(t *testing.T) {
	testutil.SetupServer(t)
	_, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "ghost"})
	if !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("err=%v want=ErrObjectNotFound", err)
	}
}

func TestPutObjectDedupSharedChunksSurviveSingleDelete(t *testing.T) {
	testutil.SetupServer(t)

	body := chunkedBody("C")
	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj1", Body: bytes.NewReader(body)}); err != nil {
		t.Fatalf("PutObject obj1: %v", err)
	}
	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj2", Body: bytes.NewReader(body)}); err != nil {
		t.Fatalf("PutObject obj2: %v", err)
	}

	meta, err := storage.GetMetadataFromBucket("b", "obj1")
	if err != nil {
		t.Fatalf("GetMetadataFromBucket: %v", err)
	}

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "obj1"}); err != nil {
		t.Fatalf("DeleteObject obj1: %v", err)
	}
	collectGarbage(t)
	if got := readObject(t, "b", "obj2"); !bytes.Equal(got, body) {
		t.Fatal("obj2 unreadable after deleting its dedup twin")
	}

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "obj2"}); err != nil {
		t.Fatalf("DeleteObject obj2: %v", err)
	}
	collectGarbage(t)
	for _, h := range meta.ChunkHashes {
		if chunkFileExists(t, h) {
			t.Errorf("chunk %s kept after both deletes and GC", h)
		}
	}
}
