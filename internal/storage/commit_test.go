package storage

import (
	"errors"
	"slices"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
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

type deletionRecorder struct{ deleted []string }

func (r *deletionRecorder) Augment(ops []database.BatchOp) ([]database.BatchOp, func(error), error) {
	for _, op := range ops {
		if op.Delete {
			r.deleted = append(r.deleted, string(op.Key))
		}
	}
	return ops, nil, nil
}

func (r *deletionRecorder) CheckRange(start, end []byte) error { return nil }

func TestCommitObjectRemoteReplicatesMultipartCleanup(t *testing.T) {
	testutil.SetupDB(t)
	SetMetadataStore(struct{ LocalMetadataStore }{})
	t.Cleanup(func() { SetMetadataStore(nil) })

	if err := StoreMultipartHeader(&MultipartHeader{UploadID: "u1", Bucket: "b", Key: "k"}); err != nil {
		t.Fatalf("StoreMultipartHeader: %v", err)
	}
	if err := StoreMultipartPart("b", "k", "u1", &MultipartPart{PartNumber: 1, ChunkHashes: []string{"h1"}}); err != nil {
		t.Fatalf("StoreMultipartPart: %v", err)
	}

	recorder := &deletionRecorder{}
	database.LocalStore().SetHook(recorder)
	t.Cleanup(database.LocalStore().ClearHook)

	m := &Metadatas{Key: "k", ChunkHashes: []string{"h1"}}
	if err := CommitObject(ObjectCommit{Bucket: "b", Current: m, CompletedUpload: &UploadRef{Key: m.Key, UploadID: "u1"}}); err != nil {
		t.Fatalf("CommitObject: %v", err)
	}

	want := []string{string(mpuKey("b", "k", "u1")), string(mpuPartKey("b", "k", "u1", 1))}
	for _, key := range want {
		if !slices.Contains(recorder.deleted, key) {
			t.Errorf("deletion of %q never reached the replication hook: %q", key, recorder.deleted)
		}
	}
}

func TestCommitEventsLandIffTheObjectCommits(t *testing.T) {
	eventKey := []byte("evq:r:test")

	tests := []struct {
		name       string
		commit     ObjectCommit
		wantErr    error
		wantObject bool
	}{
		{
			name:       "committed object carries its event",
			commit:     ObjectCommit{Bucket: "b", Current: &Metadatas{Key: "k"}},
			wantObject: true,
		},
		{
			name:    "rejected commit drops its event",
			commit:  ObjectCommit{Bucket: "b", Current: &Metadatas{Key: "k", InlineID: "a"}, Inline: &InlinePayload{ID: "b"}},
			wantErr: ErrInlineMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)

			tt.commit.Events = []database.BatchOp{{Key: eventKey, Value: []byte("event")}}
			if err := CommitObject(tt.commit); !errors.Is(err, tt.wantErr) {
				t.Fatalf("CommitObject err=%v want %v", err, tt.wantErr)
			}

			_, objErr := GetMetadataFromBucket("b", "k")
			hasEvent, err := database.LocalStore().Exist(eventKey)
			if err != nil {
				t.Fatalf("Exist: %v", err)
			}

			if (objErr == nil) != tt.wantObject || hasEvent != tt.wantObject {
				t.Fatalf("object committed=%v event present=%v, want both %v", objErr == nil, hasEvent, tt.wantObject)
			}
		})
	}
}

func TestRemoveObjectVersionCommitsEventsWithTheRemoval(t *testing.T) {
	testutil.SetupDB(t)
	eventKey := []byte("evq:r:removal")

	if err := CommitObject(ObjectCommit{Bucket: "b", Current: &Metadatas{Key: "k"}}); err != nil {
		t.Fatalf("CommitObject: %v", err)
	}

	removal := VersionRemoval{Bucket: "b", Key: "k", DropCurrent: true, Events: []database.BatchOp{{Key: eventKey, Value: []byte("event")}}}
	if err := RemoveObjectVersion(removal); err != nil {
		t.Fatalf("RemoveObjectVersion: %v", err)
	}

	if _, err := GetMetadataFromBucket("b", "k"); !errors.Is(err, ErrMetadataNotFound) {
		t.Fatalf("pointer still present: err=%v", err)
	}
	if ok, err := database.LocalStore().Exist(eventKey); err != nil || !ok {
		t.Fatalf("removal event present=%v err=%v", ok, err)
	}
}
