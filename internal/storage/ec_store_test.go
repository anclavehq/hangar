package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage/driveset"
)

const ecTestChunkSize = 512 << 10

type driveSetFixture struct {
	store   *LocalECChunkStore
	dataDir string
	drives  []string
	parity  int
	config  string
}

func setupDriveSet(t *testing.T, n, parity int) *driveSetFixture {
	t.Helper()

	tmp := t.TempDir()
	drives := make([]string, n)
	quoted := make([]string, n)
	for i := range drives {
		drives[i] = filepath.Join(tmp, fmt.Sprintf("drive%d", i))
		quoted[i] = fmt.Sprintf("%q", drives[i])
	}

	f := &driveSetFixture{dataDir: filepath.Join(tmp, "data"), drives: drives, parity: parity}
	f.writeConfig(t, quoted)
	f.reopen(t)

	t.Cleanup(func() {
		SetChunkStore(nil)
		SetChunkBackend(nil)
		diskspace.ConfigureDrives(nil, 0, 0)
		_ = database.Close()
	})
	return f
}

func (f *driveSetFixture) writeConfig(t *testing.T, quoted []string) {
	t.Helper()

	body := fmt.Sprintf(`data_directory = %q

[api]
bind_addr = ":0"

[storage]
chunk_size = %d
enable_compression = false
sync_writes = false
drives = [%s]
parity = %d
`, f.dataDir, ecTestChunkSize, strings.Join(quoted, ", "), f.parity)

	f.config = filepath.Join(filepath.Dir(f.dataDir), "config.toml")
	if err := os.WriteFile(f.config, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// reopen restarts the node: the database, its metadata copies and the drive set are opened again
// from the drives.
func (f *driveSetFixture) reopen(t *testing.T) {
	t.Helper()

	if err := database.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	if err := config.LoadServerConfig(f.config); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	store, err := OpenChunkBackend()
	if err != nil {
		t.Fatalf("OpenChunkBackend: %v", err)
	}
	f.store = store
}

func (f *driveSetFixture) pieceFiles(t *testing.T, id string) map[string]string {
	t.Helper()

	files := map[string]string{}
	for _, drive := range f.drives {
		err := filepath.WalkDir(filepath.Join(drive, chunksDirName), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), id+"_") {
				files[d.Name()] = path
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("walk %s: %v", drive, err)
		}
	}
	return files
}

func (f *driveSetFixture) pieceOn(t *testing.T, id string, kind pieceKind, index int) string {
	t.Helper()
	return f.store.piecePath(f.store.placement(id)[index], id, kind, index)
}

func (f *driveSetFixture) takeDriveAway(t *testing.T, index int) string {
	t.Helper()

	parked := f.drives[index] + ".away"
	if err := os.Rename(f.drives[index], parked); err != nil {
		t.Fatalf("park drive %d: %v", index, err)
	}
	return parked
}

func ecTestBody(size int, seed byte) []byte {
	return deterministicBytes(seed, size)
}

func ingestAll(t *testing.T, body []byte) ([]string, error) {
	t.Helper()

	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(body), "", nil)
	if err == nil {
		t.Cleanup(func() { UnpinChunks(ids) })
	}
	return ids, err
}

func mustIngest(t *testing.T, body []byte) []string {
	t.Helper()

	ids, err := ingestAll(t, body)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return ids
}

func readObject(t *testing.T, ids []string) []byte {
	t.Helper()

	var out []byte
	for _, id := range ids {
		out = append(out, readPlainChunk(t, id)...)
	}
	return out
}

func TestDriveSetStoresShardsAndReplicas(t *testing.T) {
	tests := []struct {
		name      string
		size      int
		wantKind  pieceKind
		wantFiles int
	}{
		{name: "large chunk is erasure coded", size: ecTestChunkSize, wantKind: pieceShard, wantFiles: 4},
		{name: "small chunk is replicated", size: 1000, wantKind: pieceReplica, wantFiles: 2},
		{name: "chunk just below the threshold", size: replicaThreshold - chunkHeaderLen - 1, wantKind: pieceReplica, wantFiles: 2},
		{name: "chunk at the threshold", size: replicaThreshold - chunkHeaderLen, wantKind: pieceShard, wantFiles: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupDriveSet(t, 4, 1)
			body := ecTestBody(tc.size, 7)

			ids := mustIngest(t, body)
			if len(ids) != 1 {
				t.Fatalf("chunks = %d, want 1", len(ids))
			}

			files := f.pieceFiles(t, ids[0])
			if len(files) != tc.wantFiles {
				t.Fatalf("piece files = %d (%v), want %d", len(files), files, tc.wantFiles)
			}
			drivesUsed := map[string]bool{}
			for name, path := range files {
				if !strings.Contains(name, tc.wantKind.suffix()) {
					t.Fatalf("piece %s is not of kind %q", name, tc.wantKind.suffix())
				}
				drivesUsed[strings.SplitN(strings.TrimPrefix(path, filepath.Dir(f.drives[0])+"/"), "/", 2)[0]] = true
			}
			if len(drivesUsed) != tc.wantFiles {
				t.Fatalf("pieces share drives: %v", files)
			}

			if got := readObject(t, ids); !bytes.Equal(got, body) {
				t.Fatal("object read back differs")
			}
		})
	}
}

func TestDriveSetReadSurvivesLostAndDamagedShards(t *testing.T) {
	tests := []struct {
		name    string
		damage  func(t *testing.T, f *driveSetFixture, id string)
		wantErr error
	}{
		{name: "healthy", damage: func(*testing.T, *driveSetFixture, string) {}},
		{
			name: "parity shard lost",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				removeFile(t, f.pieceOn(t, id, pieceShard, 3))
				removeFile(t, f.pieceOn(t, id, pieceShard, 4))
			},
		},
		{
			name: "data shard lost",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				removeFile(t, f.pieceOn(t, id, pieceShard, 1))
			},
		},
		{
			name: "two data shards lost",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				removeFile(t, f.pieceOn(t, id, pieceShard, 0))
				removeFile(t, f.pieceOn(t, id, pieceShard, 2))
			},
		},
		{
			name: "data shard silently corrupted",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				flipByte(t, f.pieceOn(t, id, pieceShard, 0), 4096)
			},
		},
		{
			name: "data shard truncated",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				path := f.pieceOn(t, id, pieceShard, 2)
				if err := os.Truncate(path, 100); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "more shards lost than parity",
			damage: func(t *testing.T, f *driveSetFixture, id string) {
				for i := 0; i < 3; i++ {
					removeFile(t, f.pieceOn(t, id, pieceShard, i))
				}
			},
			wantErr: ErrChunkUnreadable,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupDriveSet(t, 5, 2)
			body := ecTestBody(ecTestChunkSize, 3)
			ids := mustIngest(t, body)

			tc.damage(t, f, ids[0])

			rc, err := OpenChunk(ids[0])
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("OpenChunk err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("OpenChunk: %v", err)
			}
			rc.Close()

			if got := readObject(t, ids); !bytes.Equal(got, body) {
				t.Fatal("object read back differs")
			}
		})
	}
}

func TestDriveSetFastPathNeverReadsParity(t *testing.T) {
	f := setupDriveSet(t, 5, 2)
	body := ecTestBody(ecTestChunkSize, 5)
	ids := mustIngest(t, body)

	for i := 3; i < 5; i++ {
		if err := os.WriteFile(f.pieceOn(t, ids[0], pieceShard, i), []byte("garbage"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	set, err := f.store.loadForRead(ids[0], f.store.placement(ids[0]))
	if err != nil {
		t.Fatalf("loadForRead: %v", err)
	}
	defer set.release()

	for i := 3; i < 5; i++ {
		if set.status[i] != pieceAbsent {
			t.Fatalf("parity shard %d was read on the fast path (status %d)", i, set.status[i])
		}
	}
}

func TestDriveSetReplicaReadFallsBackToNextCopy(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	body := ecTestBody(5000, 9)
	ids := mustIngest(t, body)

	flipByte(t, f.pieceOn(t, ids[0], pieceReplica, 0), 100)
	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object read back differs after the first copy was damaged")
	}

	removeFile(t, f.pieceOn(t, ids[0], pieceReplica, 1))
	if _, err := OpenChunk(ids[0]); !errors.Is(err, ErrChunkUnreadable) {
		t.Fatalf("OpenChunk err = %v, want ErrChunkUnreadable", err)
	}
}

func TestDriveSetWriteQuorum(t *testing.T) {
	tests := []struct {
		name         string
		offline      []int
		size         int
		wantErr      error
		wantDegraded int
	}{
		{name: "all drives online", size: 2 * ecTestChunkSize},
		{name: "one drive offline keeps quorum", offline: []int{4}, size: 2 * ecTestChunkSize, wantDegraded: 2},
		{name: "two drives offline lose quorum", offline: []int{1, 3}, size: 2 * ecTestChunkSize, wantErr: ErrDrivesUnavailable},
		{name: "replicas with one copy left lose quorum", offline: []int{0, 1, 2, 3}, size: 1000, wantErr: ErrDrivesUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupDriveSet(t, 5, 2)
			for _, i := range tc.offline {
				f.takeDriveAway(t, i)
			}

			body := ecTestBody(tc.size, 11)
			ids, err := ingestAll(t, body)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ingest err = %v, want %v", err, tc.wantErr)
				}
				assertDegraded(t, 0)
				return
			}
			if err != nil {
				t.Fatalf("ingest: %v", err)
			}

			assertDegraded(t, tc.wantDegraded)
			for _, i := range tc.offline {
				if state := f.store.set.Drive(i).State(); state != driveset.StateOffline {
					t.Fatalf("drive %d state = %s, want offline", i, state)
				}
			}
			if got := readObject(t, ids); !bytes.Equal(got, body) {
				t.Fatal("object read back differs")
			}
		})
	}
}

func assertDegraded(t *testing.T, want int) {
	t.Helper()

	entries, err := listDegraded(context.Background(), "", 1000)
	if err != nil {
		t.Fatalf("listDegraded: %v", err)
	}
	if len(entries) != want {
		t.Fatalf("degraded entries = %d, want %d", len(entries), want)
	}
}

func TestDriveSetDedupCompletesMissingPieces(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	body := ecTestBody(ecTestChunkSize, 13)
	ids := mustIngest(t, body)

	lost := f.pieceOn(t, ids[0], pieceShard, 2)
	removeFile(t, lost)

	again := mustIngest(t, body)
	if again[0] != ids[0] {
		t.Fatalf("dedup produced a new chunk id %s, want %s", again[0], ids[0])
	}
	if _, err := os.Stat(lost); err != nil {
		t.Fatalf("dedup did not restore the lost shard: %v", err)
	}
	if got := len(f.pieceFiles(t, ids[0])); got != 4 {
		t.Fatalf("piece files = %d, want 4", got)
	}
}

func TestDriveSetDedupCompletesAChunkStoredWithAnotherEncoding(t *testing.T) {
	f := setupDriveSet(t, 4, 1)

	body := make([]byte, ecTestChunkSize)
	rand.NewChaCha8([32]byte{1}).Read(body[112<<10:])

	config.SetCompressionForTest(true)
	t.Cleanup(func() { config.SetCompressionForTest(false) })
	ids := mustIngest(t, body)
	removeFile(t, f.pieceOn(t, ids[0], pieceShard, 1))

	config.SetCompressionForTest(false)
	again := mustIngest(t, body)
	if again[0] != ids[0] {
		t.Fatalf("dedup produced a new chunk id %s, want %s", again[0], ids[0])
	}

	health, err := f.store.Verify(context.Background(), ids[0])
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if health.Damaged {
		t.Fatalf("health after dedup = %+v, want a whole chunk", health)
	}
	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object read back differs")
	}
}

func TestDriveSetDedupWritesNothingForIdenticalChunk(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	body := ecTestBody(3*ecTestChunkSize, 17)
	ids := mustIngest(t, body)

	before := map[string]int64{}
	for _, id := range ids {
		for name, path := range f.pieceFiles(t, id) {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = info.ModTime().UnixNano()
		}
	}

	mustIngest(t, body)
	for _, id := range ids {
		for name, path := range f.pieceFiles(t, id) {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.ModTime().UnixNano() != before[name] {
				t.Fatalf("dedup rewrote %s", name)
			}
		}
	}
}

func TestDriveSetRepairRestoresPieces(t *testing.T) {
	tests := []struct {
		name   string
		size   int
		kind   pieceKind
		damage []int
	}{
		{name: "lost data and parity shard", size: ecTestChunkSize, kind: pieceShard, damage: []int{0, 4}},
		{name: "lost replica", size: 4000, kind: pieceReplica, damage: []int{2}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupDriveSet(t, 5, 2)
			ids := mustIngest(t, ecTestBody(tc.size, 19))
			id := ids[0]

			want := map[string][]byte{}
			for name, path := range f.pieceFiles(t, id) {
				want[name] = readFile(t, path)
			}

			removeFile(t, f.pieceOn(t, id, tc.kind, tc.damage[0]))
			for _, i := range tc.damage[1:] {
				flipByte(t, f.pieceOn(t, id, tc.kind, i), 50)
			}

			health, err := f.store.Verify(context.Background(), id)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !health.Damaged || !health.Recoverable {
				t.Fatalf("health = %+v, want damaged and recoverable", health)
			}

			n, err := f.store.Repair(context.Background(), id)
			if err != nil {
				t.Fatalf("Repair: %v", err)
			}
			if n != len(tc.damage) {
				t.Fatalf("repaired %d pieces, want %d", n, len(tc.damage))
			}

			for name, path := range f.pieceFiles(t, id) {
				if !bytes.Equal(readFile(t, path), want[name]) {
					t.Fatalf("repaired piece %s differs from the original", name)
				}
			}

			health, err = f.store.Verify(context.Background(), id)
			if err != nil || health.Damaged {
				t.Fatalf("health after repair = %+v, %v", health, err)
			}
		})
	}
}

func TestDriveSetUnrecoverableChunkIsQuarantined(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(ecTestChunkSize, 23))
	id := ids[0]

	removeFile(t, f.pieceOn(t, id, pieceShard, 0))
	removeFile(t, f.pieceOn(t, id, pieceShard, 1))

	health, err := f.store.Verify(context.Background(), id)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !health.Damaged || health.Recoverable {
		t.Fatalf("health = %+v, want damaged and unrecoverable", health)
	}
	if _, err := f.store.Repair(context.Background(), id); !errors.Is(err, ErrChunkUnreadable) {
		t.Fatalf("Repair err = %v, want ErrChunkUnreadable", err)
	}

	if err := f.store.Quarantine(id); err != nil {
		t.Fatalf("Quarantine: %v", err)
	}
	if got := len(f.pieceFiles(t, id)); got != 2 {
		t.Fatalf("quarantined pieces = %d, want the 2 that were left", got)
	}
	if exists, _ := f.store.Exists(id); exists {
		t.Fatal("quarantined chunk still exists")
	}
}

func TestDriveSetWalkReportsEachChunkOnce(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(3*ecTestChunkSize+500, 29))

	temp := filepath.Join(filepath.Dir(f.pieceOn(t, ids[0], pieceShard, 0)), ".chunk-leftover.tmp")
	if err := os.WriteFile(temp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	seen := map[string]int{}
	temps := 0
	err := f.store.Walk(context.Background(), func(e ChunkEntry) error {
		if e.TempPath != "" {
			temps++
			return nil
		}
		seen[e.ID]++
		if e.Size <= 0 || e.ModTime.IsZero() {
			t.Fatalf("entry %s has no size or time: %+v", e.ID, e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}

	if len(seen) != len(ids) || temps != 1 {
		t.Fatalf("walk saw %d chunks and %d temps, want %d and 1", len(seen), temps, len(ids))
	}
	for _, id := range ids {
		if seen[id] != 1 {
			t.Fatalf("chunk %s reported %d times", id, seen[id])
		}
	}
}

func TestDriveSetTrashAndDelete(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(ecTestChunkSize+1000, 31))
	UnpinChunks(ids)

	removed, err := f.store.TrashIfUnpinned(ids[0])
	if err != nil || !removed {
		t.Fatalf("TrashIfUnpinned = %v, %v", removed, err)
	}
	if err := f.store.Delete(ids[1]); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	for _, id := range ids {
		if got := len(f.pieceFiles(t, id)); got != 0 {
			t.Fatalf("chunk %s left %d pieces", id, got)
		}
		if exists, _ := f.store.Exists(id); exists {
			t.Fatalf("chunk %s still exists", id)
		}
	}
	PinChunks(ids)
}

func TestDriveSetPinnedChunkIsNotTrashed(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(ecTestChunkSize, 37))

	removed, err := f.store.TrashIfUnpinned(ids[0])
	if err != nil || removed {
		t.Fatalf("TrashIfUnpinned on a pinned chunk = %v, %v", removed, err)
	}
	if got := len(f.pieceFiles(t, ids[0])); got != 4 {
		t.Fatalf("piece files = %d, want 4", got)
	}
}

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func flipByte(t *testing.T, path string, offset int) {
	t.Helper()

	data := readFile(t, path)
	data[offset%len(data)] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("rewrite %s: %v", path, err)
	}
}

func TestDriveSetSinkDoesNotKeepThePayload(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "replicated chunk", size: 3000},
		{name: "erasure coded chunk", size: ecTestChunkSize},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupDriveSet(t, 4, 1)
			plain := ecTestBody(tc.size, 41)
			stored := framed(ChunkLayoutV3, plain)
			id := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))

			payload := bytes.Clone(stored)
			sink := newECChunkSink(f.store)
			if err := sink.put(id, payload, func() {}); err != nil {
				t.Fatalf("put: %v", err)
			}
			for i := range payload {
				payload[i] = 0
			}
			if err := sink.flush(); err != nil {
				t.Fatalf("flush: %v", err)
			}

			rc, err := f.store.OpenRaw(id)
			if err != nil {
				t.Fatalf("OpenRaw: %v", err)
			}
			defer rc.Close()

			got := new(bytes.Buffer)
			if _, err := got.ReadFrom(rc); err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(got.Bytes(), stored) {
				t.Fatal("stored chunk changed with the caller's buffer")
			}
		})
	}
}

func TestSpaceChecksFollowASingleConfiguredDrive(t *testing.T) {
	f := setupDriveSet(t, 1, 0)
	if f.store != nil {
		t.Fatal("one drive opened a drive set")
	}

	if err := diskspace.Check(0); err != nil {
		t.Fatalf("Check with the drive in place: %v", err)
	}

	f.takeDriveAway(t, 0)
	if err := diskspace.Check(0); !errors.Is(err, diskspace.ErrDrivesUnavailable) {
		t.Fatalf("Check with the drive gone = %v, want ErrDrivesUnavailable", err)
	}
}

func TestDriveSetDedupDoesNotCountACorruptPieceAsDurable(t *testing.T) {
	f := setupDriveSet(t, 4, 2)
	body := ecTestBody(ecTestChunkSize, 83)
	ids := mustIngest(t, body)
	id := ids[0]
	order := f.store.placement(id)

	flipByte(t, f.pieceOn(t, id, pieceShard, 0), 100)
	f.takeDriveAway(t, order[1])
	f.store.set.Probe()

	if _, err := ingestAll(t, body); err != nil {
		t.Fatalf("ingest again: %v", err)
	}

	pc, status := f.store.readPiece(order[0], id, pieceShard, 0)
	putPieceBuf(pc.buf)
	if status != pieceValid {
		t.Fatalf("corrupt piece status after dedup = %d, want it rewritten", status)
	}
	assertDegraded(t, 1)
}
