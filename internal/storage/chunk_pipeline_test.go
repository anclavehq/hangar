package storage

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/testutil"
)

type syncRecorder struct {
	mu          sync.Mutex
	fileSyncs   int
	syncedTemps []string
	dirSyncs    int
	syncedAtDir []int
}

func recordChunkSyncs(t *testing.T) *syncRecorder {
	t.Helper()

	rec := &syncRecorder{}
	origFile, origDir := syncChunkFile, syncChunkDir

	syncChunkFile = func(f *os.File) error {
		rec.mu.Lock()
		rec.fileSyncs++
		rec.syncedTemps = append(rec.syncedTemps, filepath.Base(f.Name()))
		rec.mu.Unlock()
		return origFile(f)
	}
	syncChunkDir = func(dir string) error {
		rec.mu.Lock()
		rec.dirSyncs++
		rec.syncedAtDir = append(rec.syncedAtDir, rec.fileSyncs)
		rec.mu.Unlock()
		return origDir(dir)
	}

	t.Cleanup(func() { syncChunkFile, syncChunkDir = origFile, origDir })
	return rec
}

func distinctChunkBody(chunks int) []byte {
	var body []byte
	for i := 0; i < chunks; i++ {
		body = append(body, deterministicBytes(byte(i+1), 1024)...)
	}
	return body
}

func leftoverTempFiles(t *testing.T) []string {
	t.Helper()

	var temps []string
	err := filepath.WalkDir(config.ChunksPath(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), ".chunk-") {
			temps = append(temps, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk chunks: %v", err)
	}
	return temps
}

func TestChunkPipelineMakesDataDurableBeforeReturning(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)
	rec := recordChunkSyncs(t)

	const chunks = 9
	ids, _, size, err := ChunkAndHashOpts(bytes.NewReader(distinctChunkBody(chunks)), config.ChunksPath(), nil)
	if err != nil {
		t.Fatalf("ChunkAndHashOpts: %v", err)
	}
	UnpinChunks(ids)

	if len(ids) != chunks || size != chunks*1024 {
		t.Fatalf("chunks=%d size=%d want %d and %d", len(ids), size, chunks, chunks*1024)
	}
	if rec.fileSyncs != chunks {
		t.Fatalf("file syncs=%d want one per new chunk (%d)", rec.fileSyncs, chunks)
	}
	for _, name := range rec.syncedTemps {
		if !strings.HasPrefix(name, ".chunk-") {
			t.Fatalf("synced %s: data must be synced under its temp name, before the rename publishes it", name)
		}
	}
	if rec.dirSyncs == 0 {
		t.Fatal("no directory sync before returning")
	}
	for _, synced := range rec.syncedAtDir {
		if synced != chunks {
			t.Fatalf("directory synced after %d of %d file syncs", synced, chunks)
		}
	}
	for _, id := range ids {
		if _, err := os.Stat(config.ChunkHashToPath(id)); err != nil {
			t.Fatalf("chunk %s not published: %v", id, err)
		}
	}
	if temps := leftoverTempFiles(t); len(temps) != 0 {
		t.Fatalf("temp files left behind: %v", temps)
	}
}

func TestChunkPipelineSyncsChunksConcurrently(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	arrived := make(chan struct{}, 2)
	overlap := make(chan struct{})
	var once sync.Once

	orig := syncChunkFile
	syncChunkFile = func(f *os.File) error {
		arrived <- struct{}{}
		if len(arrived) == 2 {
			once.Do(func() { close(overlap) })
		}
		select {
		case <-overlap:
		case <-time.After(5 * time.Second):
		}
		<-arrived
		return orig(f)
	}
	t.Cleanup(func() { syncChunkFile = orig })

	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(distinctChunkBody(4)), config.ChunksPath(), nil)
	if err != nil {
		t.Fatalf("ChunkAndHashOpts: %v", err)
	}
	UnpinChunks(ids)

	select {
	case <-overlap:
	default:
		t.Fatal("chunk file syncs ran one after another")
	}
}

func TestChunkPipelineSyncFailureFailsWrite(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	errDisk := errors.New("disk on fire")
	orig := syncChunkFile
	syncChunkFile = func(f *os.File) error {
		return errDisk
	}
	t.Cleanup(func() { syncChunkFile = orig })

	body := distinctChunkBody(5)
	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), nil)
	if !errors.Is(err, errDisk) {
		t.Fatalf("err=%v want sync failure", err)
	}
	if ids != nil {
		t.Fatalf("ids=%v want none on failure", ids)
	}

	for i := 0; i < 5; i++ {
		id := chunkID(currentChunkLayout, currentChunkLayout.digest(body[i*1024:(i+1)*1024]))
		if IsChunkPinned(id) {
			t.Fatalf("chunk %s still pinned after a failed write", id)
		}
		if _, err := os.Stat(config.ChunkHashToPath(id)); err == nil {
			t.Fatalf("unsynced chunk %s was published", id)
		}
	}
	if temps := leftoverTempFiles(t); len(temps) != 0 {
		t.Fatalf("temp files left behind: %v", temps)
	}
}

func TestChunkFileSyncFollowsSyncWrites(t *testing.T) {
	tests := []struct {
		name          string
		syncWrites    bool
		wantFileSyncs int
	}{
		{name: "sync_writes on fsyncs every new chunk", syncWrites: true, wantFileSyncs: 4},
		{name: "sync_writes off skips chunk fsyncs", syncWrites: false, wantFileSyncs: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			cfg := config.ServerConfig()
			prev := cfg.Storage.SyncWrites
			syncWrites := tc.syncWrites
			cfg.Storage.SyncWrites = &syncWrites
			t.Cleanup(func() { cfg.Storage.SyncWrites = prev })

			rec := recordChunkSyncs(t)

			ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(distinctChunkBody(4)), config.ChunksPath(), nil)
			if err != nil {
				t.Fatalf("ChunkAndHashOpts: %v", err)
			}
			UnpinChunks(ids)

			if rec.fileSyncs != tc.wantFileSyncs {
				t.Fatalf("file syncs=%d want %d", rec.fileSyncs, tc.wantFileSyncs)
			}
			for _, id := range ids {
				if _, err := os.Stat(config.ChunkHashToPath(id)); err != nil {
					t.Fatalf("chunk %s not published: %v", id, err)
				}
			}
		})
	}
}

func TestChunkSinkRecreatesVanishedCachedShardDir(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)

	body := distinctChunkBody(1)
	first, _, _, err := ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), nil)
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	UnpinChunks(first)

	shard := filepath.Dir(config.ChunkHashToPath(first[0]))
	if err := os.RemoveAll(filepath.Dir(shard)); err != nil {
		t.Fatalf("remove shard dir: %v", err)
	}

	again, _, _, err := ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), nil)
	if err != nil {
		t.Fatalf("upload after its cached shard dir vanished: %v", err)
	}
	UnpinChunks(again)

	if _, err := os.Stat(config.ChunkHashToPath(again[0])); err != nil {
		t.Fatalf("chunk not rewritten into a recreated shard dir: %v", err)
	}
	if !knownChunkDirs.contains(again[0]) {
		t.Fatal("shard dir not remembered after the write")
	}
}
