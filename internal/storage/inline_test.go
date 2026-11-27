package storage

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/testutil"
)

type remoteMetadataStore struct {
	LocalMetadataStore
}

func TestIngestObjectInlinesOnlyWithLocalMetadata(t *testing.T) {
	tests := []struct {
		name       string
		remote     bool
		wantInline bool
	}{
		{name: "local metadata store inlines small objects", wantInline: true},
		{name: "clustered metadata store keeps chunk files", remote: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			if tc.remote {
				SetMetadataStore(remoteMetadataStore{})
				t.Cleanup(func() { SetMetadataStore(nil) })
			}

			ingested, err := IngestObject(bytes.NewReader([]byte("small body")), nil)
			if err != nil {
				t.Fatalf("IngestObject: %v", err)
			}
			UnpinChunks(ingested.ChunkIDs)

			if got := ingested.Inline != nil; got != tc.wantInline {
				t.Fatalf("inline=%v want %v", got, tc.wantInline)
			}
			if got := len(ingested.ChunkIDs) > 0; got == tc.wantInline {
				t.Fatalf("chunks=%d with inline=%v", len(ingested.ChunkIDs), tc.wantInline)
			}
		})
	}
}

func TestRemoteCommitRejectsInlinePayload(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	SetMetadataStore(remoteMetadataStore{})
	t.Cleanup(func() { SetMetadataStore(nil) })

	payload := &InlinePayload{ID: "00", Data: []byte("x")}
	err := CommitObject(ObjectCommit{Bucket: "b", Current: &Metadatas{Key: "k", InlineID: payload.ID}, Inline: payload})
	if err == nil {
		t.Fatal("remote commit accepted an inline payload")
	}
}

func TestLocalCommitRejectsMismatchedInlinePayload(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	payload := &InlinePayload{ID: "aa", Data: []byte("x")}
	err := CommitObject(ObjectCommit{Bucket: "b", Current: &Metadatas{Key: "k", InlineID: "bb"}, Inline: payload})
	if !errors.Is(err, ErrInlineMismatch) {
		t.Fatalf("err=%v want ErrInlineMismatch", err)
	}
}

func TestSweepOrphanInlinePayloadsWaitsForGrace(t *testing.T) {
	const grace = time.Hour
	start := time.Unix(1_800_000_000, 0)

	tests := []struct {
		name        string
		secondSweep time.Time
		wantDeleted int
		wantPresent bool
	}{
		{name: "orphan seen again within grace is kept", secondSweep: start.Add(grace / 2), wantDeleted: 0, wantPresent: true},
		{name: "orphan past grace is deleted", secondSweep: start.Add(grace), wantDeleted: 1, wantPresent: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			payload := &InlinePayload{ID: "0123456789abcdef0123456789abcdef", Data: []byte("x")}
			current := &Metadatas{Key: "k", InlineID: payload.ID}
			if err := CommitObject(ObjectCommit{Bucket: "b", Current: current, Inline: payload}); err != nil {
				t.Fatalf("CommitObject: %v", err)
			}
			if _, err := DeleteMetadataFromBucket("b", "k"); err != nil {
				t.Fatalf("DeleteMetadataFromBucket: %v", err)
			}

			first, err := SweepOrphanInlinePayloads(false, start, grace)
			if err != nil {
				t.Fatalf("first sweep: %v", err)
			}
			if first.Orphans != 1 || first.Deleted != 0 {
				t.Fatalf("first sweep orphans=%d deleted=%d want 1 and 0", first.Orphans, first.Deleted)
			}

			second, err := SweepOrphanInlinePayloads(false, tc.secondSweep, grace)
			if err != nil {
				t.Fatalf("second sweep: %v", err)
			}
			if second.Deleted != tc.wantDeleted {
				t.Fatalf("second sweep deleted=%d want %d", second.Deleted, tc.wantDeleted)
			}

			_, loadErr := loadInlinePayload(payload.ID)
			if present := loadErr == nil; present != tc.wantPresent {
				t.Fatalf("payload present=%v want %v (err=%v)", present, tc.wantPresent, loadErr)
			}
		})
	}
}

func TestSweepOrphanInlinePayloadsKeepsReferencedPayload(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	payload := &InlinePayload{ID: "fedcba9876543210fedcba9876543210", Data: []byte("x")}
	current := &Metadatas{Key: "k", InlineID: payload.ID}
	if err := CommitObject(ObjectCommit{Bucket: "b", Current: current, Inline: payload}); err != nil {
		t.Fatalf("CommitObject: %v", err)
	}

	start := time.Unix(1_800_000_000, 0)
	for _, at := range []time.Time{start, start.Add(48 * time.Hour)} {
		stats, err := SweepOrphanInlinePayloads(false, at, time.Hour)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if stats.Orphans != 0 || stats.Deleted != 0 {
			t.Fatalf("orphans=%d deleted=%d want 0 and 0", stats.Orphans, stats.Deleted)
		}
	}
}
