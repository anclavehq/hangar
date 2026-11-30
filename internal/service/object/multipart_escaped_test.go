package object

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

const (
	collidedBucket     = "collide"
	collidedEscapedKey = "a%20b.bin"
	collidedDecodedKey = "a b.bin"
)

func seedCollidedUpload(t *testing.T) string {
	t.Helper()
	testutil.SetupServer(t)
	setupMpuBucket(t, collidedBucket)

	putTestObject(t, collidedBucket, collidedEscapedKey, []byte("escaped"))
	putTestObject(t, collidedBucket, collidedDecodedKey, []byte("decoded"))

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: collidedBucket, Key: collidedEscapedKey})
	if err != nil {
		t.Fatalf("initiate: %v", err)
	}
	if _, err := UploadPart(&UploadPartRequest{Bucket: collidedBucket, Key: collidedEscapedKey, UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader([]byte("part-one|"))}); err != nil {
		t.Fatalf("upload part 1: %v", err)
	}

	stats, err := storage.MigrateEscapedObjectKeys()
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if stats.Collisions == 0 {
		t.Fatalf("stats = %+v, want a collision", stats)
	}
	if _, err := storage.GetMultipartHeader(collidedBucket, collidedEscapedKey, init.UploadID); err != nil {
		t.Fatalf("collided upload no longer under its escaped name: %v", err)
	}

	return init.UploadID
}

func TestMultipartOnCollidedEscapedKey(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T, uploadID string)
	}{
		{name: "upload part then complete with decoded key", run: func(t *testing.T, uploadID string) {
			if _, err := UploadPart(&UploadPartRequest{Bucket: collidedBucket, Key: collidedDecodedKey, UploadID: uploadID, PartNumber: 2, Body: bytes.NewReader([]byte("part-two"))}); err != nil {
				t.Fatalf("upload part 2 with decoded key: %v", err)
			}

			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: collidedBucket, Key: collidedDecodedKey, UploadID: uploadID, Parts: []int{1, 2}}); err != nil {
				t.Fatalf("complete with decoded key: %v", err)
			}

			if got := getTestObject(t, collidedBucket, collidedDecodedKey); string(got) != "part-one|part-two" {
				t.Fatalf("decoded object = %q, want the completed upload", got)
			}
			if got := getTestObject(t, collidedBucket, collidedEscapedKey); string(got) != "escaped" {
				t.Fatalf("escaped object = %q, want it untouched", got)
			}
			if _, err := storage.GetMultipartHeader(collidedBucket, collidedEscapedKey, uploadID); !errors.Is(err, storage.ErrMultipartNotFound) {
				t.Fatalf("upload header still present after complete: err=%v", err)
			}
			if parts, err := storage.ListMultipartParts(collidedBucket, collidedEscapedKey, uploadID); err != nil || len(parts) != 0 {
				t.Fatalf("upload parts after complete = %d err=%v, want none", len(parts), err)
			}
		}},
		{name: "list parts with decoded key", run: func(t *testing.T, uploadID string) {
			res, err := ListPartsService(collidedBucket, collidedDecodedKey, uploadID)
			if err != nil {
				t.Fatalf("list parts: %v", err)
			}
			if res.Count != 1 || res.Parts[0].PartNumber != 1 {
				t.Fatalf("parts = %+v, want part 1", res.Parts)
			}
		}},
		{name: "abort with decoded key", run: func(t *testing.T, uploadID string) {
			if err := AbortMultipart(&AbortMultipartRequest{Bucket: collidedBucket, Key: collidedDecodedKey, UploadID: uploadID}); err != nil {
				t.Fatalf("abort: %v", err)
			}
			if _, err := storage.GetMultipartHeader(collidedBucket, collidedEscapedKey, uploadID); !errors.Is(err, storage.ErrMultipartNotFound) {
				t.Fatalf("upload header still present after abort: err=%v", err)
			}
		}},
		{name: "unrelated decoded key does not match", run: func(t *testing.T, uploadID string) {
			_, err := UploadPart(&UploadPartRequest{Bucket: collidedBucket, Key: "a c.bin", UploadID: uploadID, PartNumber: 2, Body: bytes.NewReader([]byte("x"))})
			if !errors.Is(err, ErrMultipartNotFound) {
				t.Fatalf("upload part on another key: err=%v, want ErrMultipartNotFound", err)
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t, seedCollidedUpload(t))
		})
	}
}
