package storage

import (
	"errors"
	"testing"

	"github.com/sowahq/hangar/internal/testutil"
)

var errPointerWrite = errors.New("pointer write refused")

type failingPointerStore struct{ LocalMetadataStore }

func (failingPointerStore) PutRaw(string, string, []byte) error { return errPointerWrite }

func TestCommitObjectWritesVersionAndPointer(t *testing.T) {
	tests := []struct {
		name  string
		store MetadataStore
	}{
		{"local batch", LocalMetadataStore{}},
		{"delegated store", struct{ LocalMetadataStore }{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			SetMetadataStore(tt.store)
			t.Cleanup(func() { SetMetadataStore(nil) })

			m := &Metadatas{Key: "k", VersionID: "v1", ChunkHashes: []string{"h1"}}
			if err := CommitObject(ObjectCommit{Bucket: "b", Current: m}); err != nil {
				t.Fatalf("CommitObject: %v", err)
			}

			if _, err := GetObjectVersion("b", "k", "v1"); err != nil {
				t.Errorf("version record missing: %v", err)
			}
			cur, err := GetMetadataFromBucket("b", "k")
			if err != nil {
				t.Fatalf("current pointer missing: %v", err)
			}
			if cur.VersionID != "v1" {
				t.Errorf("current VersionID: got=%q want=v1", cur.VersionID)
			}
		})
	}
}

func TestCommitObjectPointerFailureLeavesNoOrphanVersion(t *testing.T) {
	testutil.SetupDB(t)
	SetMetadataStore(failingPointerStore{})
	t.Cleanup(func() { SetMetadataStore(nil) })

	archived := &Metadatas{Key: "k", VersionID: "legacy", ChunkHashes: []string{"h0"}}
	m := &Metadatas{Key: "k", VersionID: "v1", ChunkHashes: []string{"h1"}}

	err := CommitObject(ObjectCommit{Bucket: "b", Current: m, ArchiveVersions: []*Metadatas{archived}})
	if !errors.Is(err, errPointerWrite) {
		t.Fatalf("CommitObject err=%v want=%v", err, errPointerWrite)
	}

	versions, err := ListObjectVersions("b", "k")
	if err != nil {
		t.Fatalf("ListObjectVersions: %v", err)
	}
	if len(versions) != 0 {
		t.Errorf("orphan version records left after failed commit: %d", len(versions))
	}
}

func TestCommitObjectCompletesMultipartAtomically(t *testing.T) {
	testutil.SetupDB(t)

	if err := StoreMultipartHeader(&MultipartHeader{UploadID: "u1", Bucket: "b", Key: "k"}); err != nil {
		t.Fatalf("StoreMultipartHeader: %v", err)
	}
	if err := StoreMultipartPart("b", "k", "u1", &MultipartPart{PartNumber: 1, ChunkHashes: []string{"h1"}}); err != nil {
		t.Fatalf("StoreMultipartPart: %v", err)
	}

	m := &Metadatas{Key: "k", ChunkHashes: []string{"h1"}}
	if err := CommitObject(ObjectCommit{Bucket: "b", Current: m, CompletedUpload: &UploadRef{Key: m.Key, UploadID: "u1"}}); err != nil {
		t.Fatalf("CommitObject: %v", err)
	}

	if _, err := GetMultipartHeader("b", "k", "u1"); !errors.Is(err, ErrMultipartNotFound) {
		t.Errorf("multipart header still present: err=%v", err)
	}
	parts, err := ListMultipartParts("b", "k", "u1")
	if err != nil {
		t.Fatalf("ListMultipartParts: %v", err)
	}
	if len(parts) != 0 {
		t.Errorf("multipart parts still present: %d", len(parts))
	}
	if _, err := GetMetadataFromBucket("b", "k"); err != nil {
		t.Errorf("completed object missing: %v", err)
	}
}
