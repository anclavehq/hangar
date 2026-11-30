package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/testutil"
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

			ingested, err := IngestObject(bytes.NewReader([]byte("small body")), nil, IngestGuard{})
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

			first, err := sweepInlineForTest(t, start, grace)
			if err != nil {
				t.Fatalf("first sweep: %v", err)
			}
			if first.Orphans != 1 || first.Deleted != 0 {
				t.Fatalf("first sweep orphans=%d deleted=%d want 1 and 0", first.Orphans, first.Deleted)
			}

			second, err := sweepInlineForTest(t, tc.secondSweep, grace)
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
		stats, err := sweepInlineForTest(t, at, time.Hour)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if stats.Orphans != 0 || stats.Deleted != 0 {
			t.Fatalf("orphans=%d deleted=%d want 0 and 0", stats.Orphans, stats.Deleted)
		}
	}
}

func sweepInlineForTest(t *testing.T, now time.Time, grace time.Duration) (*InlineSweepStats, error) {
	t.Helper()

	live, err := MarkLive(context.Background())
	if err != nil {
		t.Fatalf("MarkLive: %v", err)
	}
	defer live.Close()

	return SweepOrphanInlinePayloads(context.Background(), live, false, now, grace)
}

func TestSweepOrphanInlinePayloadsAcrossBatches(t *testing.T) {
	tests := []struct {
		name    string
		orphans int
		live    int
	}{
		{name: "single batch", orphans: 10, live: 3},
		{name: "several batches", orphans: 3*inlineSweepBatchOps + 7, live: 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			for i := 0; i < tc.orphans+tc.live; i++ {
				id := fmt.Sprintf("%032x", i)
				current := &Metadatas{Key: id, InlineID: id}
				if err := CommitObject(ObjectCommit{Bucket: "b", Current: current, Inline: &InlinePayload{ID: id, Data: []byte("x")}}); err != nil {
					t.Fatalf("CommitObject: %v", err)
				}
				if i < tc.orphans {
					if _, err := DeleteMetadataFromBucket("b", id); err != nil {
						t.Fatalf("DeleteMetadataFromBucket: %v", err)
					}
				}
			}

			start := time.Unix(1_800_000_000, 0)
			first, err := sweepInlineForTest(t, start, time.Hour)
			if err != nil || first.Orphans != tc.orphans || first.Deleted != 0 {
				t.Fatalf("first sweep=%+v err=%v want %d orphans marked", first, err, tc.orphans)
			}

			second, err := sweepInlineForTest(t, start.Add(2*time.Hour), time.Hour)
			if err != nil || second.Deleted != tc.orphans || second.FreedBytes != int64(tc.orphans) {
				t.Fatalf("second sweep=%+v err=%v want %d deleted", second, err, tc.orphans)
			}

			for i := 0; i < tc.orphans+tc.live; i++ {
				_, loadErr := loadInlinePayload(fmt.Sprintf("%032x", i))
				if present, want := loadErr == nil, i >= tc.orphans; present != want {
					t.Fatalf("payload %d present=%v want %v", i, present, want)
				}
			}
		})
	}
}
