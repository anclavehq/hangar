package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

func writeAgedChunkFile(t *testing.T, path string, age time.Duration) {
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
}

func TestTrashChunkIfUnpinnedUnlinksOutsideShardLock(t *testing.T) {
	tests := []struct {
		name       string
		pinned     bool
		wantMoved  bool
		wantUnlink bool
	}{
		{name: "orphan is unlinked once the shard lock is released", pinned: false, wantMoved: true, wantUnlink: true},
		{name: "pinned chunk stays in place", pinned: true, wantMoved: false, wantUnlink: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if err := EmptyChunkTrash(); err != nil {
				t.Fatalf("EmptyChunkTrash: %v", err)
			}

			id := "ab" + tc.name
			path := filepath.Join(config.ChunksPath(), "ab", "cd", id)
			writeAgedChunkFile(t, path, 2*time.Hour)

			if tc.pinned {
				PinChunk(id)
				defer unpinChunk(id)
			}

			unlinked := false
			prev := unlinkTrashedChunk
			unlinkTrashedChunk = func(name string) error {
				lockFree := make(chan struct{})
				go func() {
					IsChunkPinned(id)
					close(lockFree)
				}()
				select {
				case <-lockFree:
				case <-time.After(2 * time.Second):
					return errors.New("unlink ran under the pin shard lock")
				}

				unlinked = true
				return prev(name)
			}
			t.Cleanup(func() { unlinkTrashedChunk = prev })

			moved, err := TrashChunkIfUnpinned(id, path)
			if err != nil {
				t.Fatalf("TrashChunkIfUnpinned: %v", err)
			}
			if moved != tc.wantMoved || unlinked != tc.wantUnlink {
				t.Fatalf("moved=%v unlinked=%v want %v and %v", moved, unlinked, tc.wantMoved, tc.wantUnlink)
			}

			_, statErr := os.Stat(path)
			if present := statErr == nil; present != tc.pinned {
				t.Fatalf("chunk present=%v want %v", present, tc.pinned)
			}

			entries, err := os.ReadDir(chunkTrashDir())
			if err != nil || len(entries) != 0 {
				t.Fatalf("trash entries=%d err=%v want empty", len(entries), err)
			}
		})
	}
}

func TestEmptyChunkTrashRecoversAfterCrash(t *testing.T) {
	testutil.SetupServer(t)

	leftover := filepath.Join(chunkTrashDir(), "deadbeef.v3.7")
	writeAgedChunkFile(t, leftover, time.Minute)

	if err := EmptyChunkTrash(); err != nil {
		t.Fatalf("EmptyChunkTrash: %v", err)
	}
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("crash leftover still in trash: %v", err)
	}
}

func TestSweepStaleChunkTemps(t *testing.T) {
	tests := []struct {
		name        string
		file        string
		age         time.Duration
		processAge  time.Duration
		wantRemoved bool
		wantSwept   int
	}{
		{name: "crash leftover past grace", file: ".chunk-1.tmp", age: 2 * time.Hour, processAge: time.Minute, wantRemoved: true, wantSwept: 1},
		{name: "young temp within grace", file: ".chunk-2.tmp", age: 5 * time.Minute, processAge: 24 * time.Hour, wantRemoved: false},
		{name: "old temp written by this process", file: ".chunk-3.tmp", age: 2 * time.Hour, processAge: 3 * time.Hour, wantRemoved: false},
		{name: "chunk files are never temps", file: "0123456789abcdef0123456789abcdef.v3", age: 48 * time.Hour, processAge: time.Minute, wantRemoved: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)

			prevStart := processStart
			processStart = time.Now().Add(-tc.processAge)
			t.Cleanup(func() { processStart = prevStart })

			path := filepath.Join(config.ChunksPath(), "01", "23", tc.file)
			writeAgedChunkFile(t, path, tc.age)

			swept, err := SweepStaleChunkTemps(context.Background(), time.Hour, time.Now())
			if err != nil {
				t.Fatalf("SweepStaleChunkTemps: %v", err)
			}

			_, statErr := os.Stat(path)
			if removed := errors.Is(statErr, os.ErrNotExist); removed != tc.wantRemoved || swept != tc.wantSwept {
				t.Fatalf("removed=%v swept=%d want %v and %d", removed, swept, tc.wantRemoved, tc.wantSwept)
			}
		})
	}
}
