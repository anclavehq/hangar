package storage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage/driveset"
)

func newTestHealer(t *testing.T, f *driveSetFixture) *Healer {
	t.Helper()

	h := NewHealer(f.store, HealerConfig{})
	InstallHealer(h)
	t.Cleanup(func() { InstallHealer(nil) })
	return h
}

func assertAllPieces(t *testing.T, f *driveSetFixture, ids []string, want map[string]int) {
	t.Helper()

	for _, id := range ids {
		if got := len(f.pieceFiles(t, id)); got != want[id] {
			t.Fatalf("chunk %s has %d pieces, want %d", id, got, want[id])
		}
	}
}

func pieceCounts(t *testing.T, f *driveSetFixture, ids []string) map[string]int {
	t.Helper()

	counts := map[string]int{}
	for _, id := range ids {
		counts[id] = len(f.pieceFiles(t, id))
	}
	return counts
}

func TestHealerRewritesDegradedChunksWhenTheDriveReturns(t *testing.T) {
	f := setupDriveSet(t, 5, 2)
	h := newTestHealer(t, f)

	parked := f.takeDriveAway(t, 2)
	body := ecTestBody(2*ecTestChunkSize+700, 43)
	ids := mustIngest(t, body)
	UnpinChunks(ids)
	defer PinChunks(ids)

	touched := 0
	for _, id := range ids {
		kind := kindForPayload(ecTestChunkSize)
		if id == ids[len(ids)-1] {
			kind = pieceReplica
		}
		if slices.Contains(f.store.placement(id)[:f.store.pieceCount(kind)], 2) {
			touched++
		}
	}
	assertDegraded(t, touched)

	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass with the drive still away: %v", err)
	}
	assertDegraded(t, touched)

	if err := os.Rename(parked, f.drives[2]); err != nil {
		t.Fatal(err)
	}
	if changed := f.store.set.Probe(); len(changed) != 1 {
		t.Fatalf("probe brought back %v, want drive 2", changed)
	}

	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	assertDegraded(t, 0)
	if DegradedChunks() != 0 {
		t.Fatalf("degraded gauge = %d, want 0", DegradedChunks())
	}

	want := map[string]int{}
	for _, id := range ids {
		want[id] = 5
	}
	want[ids[len(ids)-1]] = 3
	assertAllPieces(t, f, ids, want)

	if st := h.Status(); st.PiecesRepaired != int64(touched) {
		t.Fatalf("status = %+v, want %d pieces repaired", st, touched)
	}
}

func TestHealerRefillsAWipedDrive(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	h := newTestHealer(t, f)

	body := ecTestBody(3*ecTestChunkSize+100, 47)
	ids := mustIngest(t, body)
	UnpinChunks(ids)
	defer PinChunks(ids)
	want := pieceCounts(t, f, ids)

	if err := os.RemoveAll(f.drives[1]); err != nil {
		t.Fatal(err)
	}
	f.store.set.Probe()
	if state := f.store.set.Drive(1).State(); state != driveset.StateOffline {
		t.Fatalf("wiped drive state = %s, want offline", state)
	}
	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object unreadable with one drive wiped")
	}

	if err := os.MkdirAll(f.drives[1], 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestFullHeal(); err != nil {
		t.Fatalf("RequestFullHeal: %v", err)
	}
	if state := f.store.set.Drive(1).State(); state != driveset.StateMissing {
		t.Fatalf("empty directory state = %s before the replace, want missing", state)
	}
	if _, err := ReplaceDrive(f.drives[1]); err != nil {
		t.Fatalf("ReplaceDrive: %v", err)
	}
	if state := f.store.set.Drive(1).State(); state != driveset.StateHealing {
		t.Fatalf("replacement state = %s, want healing", state)
	}

	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	assertAllPieces(t, f, ids, want)
	if state := f.store.set.Drive(1).State(); state != driveset.StateOnline {
		t.Fatalf("refilled drive state = %s, want online", state)
	}
	if st := h.Status(); st.LastFullFinished == nil || st.FullPassRequested {
		t.Fatalf("status = %+v, want a finished full pass", st)
	}
}

func TestHealerRefillsADriveReplacedAfterARestart(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(2*ecTestChunkSize, 53))
	UnpinChunks(ids)
	defer PinChunks(ids)
	want := pieceCounts(t, f, ids)

	if err := os.RemoveAll(f.drives[3]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.drives[3], 0o755); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)

	h := newTestHealer(t, f)
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass before the replace: %v", err)
	}
	if got := len(f.pieceFiles(t, ids[0])); got != want[ids[0]]-1 {
		t.Fatalf("pieces before the replace = %d, want %d: an empty directory was refilled unasked", got, want[ids[0]]-1)
	}

	if _, err := ReplaceDrive(f.drives[3]); err != nil {
		t.Fatalf("ReplaceDrive: %v", err)
	}
	if !h.full.Load() {
		t.Fatal("a replace did not request a full pass")
	}
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	assertAllPieces(t, f, ids, want)
}

func TestHealWithoutDriveSet(t *testing.T) {
	InstallHealer(nil)

	if _, err := ReplaceDrive(t.TempDir()); err != ErrNoDriveSet {
		t.Fatalf("ReplaceDrive err = %v, want ErrNoDriveSet", err)
	}
	if _, err := RequestFullHeal(); err != ErrNoDriveSet {
		t.Fatalf("RequestFullHeal err = %v, want ErrNoDriveSet", err)
	}
	if _, err := CurrentHeal(); err != ErrNoDriveSet {
		t.Fatalf("CurrentHeal err = %v, want ErrNoDriveSet", err)
	}
}

func TestHealerMovesSingleDirectoryChunksOntoTheDriveSet(t *testing.T) {
	setupChunker(t, false)
	dataDir := config.DataPath()
	body := ecTestBody(5000, 59)
	ids := ingestChunks(t, body, nil)
	UnpinChunks(ids)
	defer PinChunks(ids)

	legacyFiles := chunkFileCount(t)
	if legacyFiles == 0 {
		t.Fatal("no single-directory chunks to migrate")
	}

	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	drives := make([]string, 4)
	quoted := make([]string, 4)
	for i := range drives {
		drives[i] = filepath.Join(root, "d"+string(rune('0'+i)))
		quoted[i] = `"` + drives[i] + `"`
	}
	f := &driveSetFixture{dataDir: dataDir, drives: drives, parity: 1}
	f.writeConfig(t, quoted)
	f.reopen(t)
	t.Cleanup(func() {
		SetChunkStore(nil)
		SetChunkBackend(nil)
	})

	if !f.store.legacy.Load() {
		t.Fatal("single-directory chunks were not detected")
	}
	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object unreadable before migration")
	}

	h := newTestHealer(t, f)
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	if f.store.legacy.Load() {
		t.Fatal("migration did not finish")
	}
	if hasChunkFiles(filepath.Join(dataDir, chunksDirName)) {
		t.Fatal("single-directory chunk files left behind")
	}
	for _, id := range ids {
		if got := len(f.pieceFiles(t, id)); got != 2 {
			t.Fatalf("migrated chunk %s has %d pieces, want 2 replicas", id, got)
		}
	}
	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object unreadable after migration")
	}
	if st := h.Status(); st.ChunksMigrated != int64(len(ids)) {
		t.Fatalf("migrated %d chunks, want %d", st.ChunksMigrated, len(ids))
	}
}

func TestMigrationLeavesAChunkThatFailsVerification(t *testing.T) {
	f := setupDriveSet(t, 4, 1)

	plain := ecTestBody(3000, 61)
	id := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(plain))
	legacy := f.store.legacyPath(id)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("bit rot, not the chunk"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)

	h := newTestHealer(t, f)
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("unverifiable chunk was removed: %v", err)
	}
	if got := len(f.pieceFiles(t, id)); got != 0 {
		t.Fatalf("unverifiable chunk was spread over %d pieces", got)
	}
	if !f.store.legacy.Load() {
		t.Fatal("migration claims to be done with a chunk left behind")
	}
}

func TestHealerRefillsADriveWipedAndReplacedBetweenProbes(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	h := newTestHealer(t, f)

	ids := mustIngest(t, ecTestBody(3*ecTestChunkSize+100, 67))
	UnpinChunks(ids)
	defer PinChunks(ids)
	want := pieceCounts(t, f, ids)

	if err := os.RemoveAll(f.drives[2]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.drives[2], 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := RequestFullHeal(); err != nil {
		t.Fatalf("RequestFullHeal: %v", err)
	}
	if state := f.store.set.Drive(2).State(); state != driveset.StateMissing {
		t.Fatalf("empty directory state = %s, want missing", state)
	}
	if _, err := ReplaceDrive(f.drives[2]); err != nil {
		t.Fatalf("ReplaceDrive: %v", err)
	}
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	assertAllPieces(t, f, ids, want)
	if state := f.store.set.Drive(2).State(); state != driveset.StateOnline {
		t.Fatalf("refilled drive state = %s, want online", state)
	}
}

func writeLegacyCopy(t *testing.T, f *driveSetFixture, id string) string {
	t.Helper()

	stored, err := f.store.readStored(id)
	if err != nil {
		t.Fatal(err)
	}
	legacy := f.store.legacyPath(id)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, stored, 0o644); err != nil {
		t.Fatal(err)
	}
	return legacy
}

func TestLegacyChunkServesAPartialMigration(t *testing.T) {
	f := setupDriveSet(t, 5, 2)
	body := ecTestBody(ecTestChunkSize, 71)
	ids := mustIngest(t, body)
	id := ids[0]

	legacy := writeLegacyCopy(t, f, id)
	for i := 2; i < f.store.pieceCount(pieceShard); i++ {
		removeFile(t, f.pieceOn(t, id, pieceShard, i))
	}
	f.reopen(t)

	if got := readObject(t, ids); !bytes.Equal(got, body) {
		t.Fatal("object unreadable while its migration is partial")
	}

	health, err := f.store.Verify(context.Background(), id)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if health.Damaged {
		t.Fatalf("health = %+v, want the intact legacy copy to count", health)
	}

	if err := f.store.Quarantine(id); err != nil {
		t.Fatalf("Quarantine: %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy copy that verifies was quarantined: %v", err)
	}
}

func TestFailedMigrationRemovesThePiecesItWrote(t *testing.T) {
	f := setupDriveSet(t, 5, 2)
	ids := mustIngest(t, ecTestBody(ecTestChunkSize, 73))
	id := ids[0]

	legacy := writeLegacyCopy(t, f, id)
	for _, path := range f.pieceFiles(t, id) {
		removeFile(t, path)
	}
	f.reopen(t)

	for _, i := range []int{0, 1, 2} {
		f.takeDriveAway(t, i)
	}
	f.store.set.Probe()

	if _, err := f.store.migrateChunk(id); !errors.Is(err, ErrDrivesUnavailable) {
		t.Fatalf("migrateChunk err = %v, want ErrDrivesUnavailable", err)
	}
	if got := len(f.pieceFiles(t, id)); got != 0 {
		t.Fatalf("failed migration left %d pieces behind", got)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy chunk lost: %v", err)
	}
}

func TestHealerResumesARefillAfterARestart(t *testing.T) {
	f := setupDriveSet(t, 4, 1)
	ids := mustIngest(t, ecTestBody(3*ecTestChunkSize+100, 79))
	UnpinChunks(ids)
	defer PinChunks(ids)
	want := pieceCounts(t, f, ids)

	if err := os.RemoveAll(f.drives[2]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.drives[2], 0o755); err != nil {
		t.Fatal(err)
	}
	f.store.set.Probe()
	if _, err := ReplaceDrive(f.drives[2]); err != nil {
		t.Fatalf("ReplaceDrive: %v", err)
	}

	f.reopen(t)
	h := newTestHealer(t, f)
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	assertAllPieces(t, f, ids, want)
	if state := f.store.set.Drive(2).State(); state != driveset.StateOnline {
		t.Fatalf("refilled drive state = %s, want online", state)
	}
}

func TestHealerRunsTheDailyFullPassAcrossRestarts(t *testing.T) {
	f := setupDriveSet(t, 4, 1)

	first := newTestHealer(t, f)
	if err := first.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if st := first.Status(); st.LastFullStarted != nil {
		t.Fatal("a full pass ran right after the first start")
	}

	if err := storeFullPassBaseline(time.Now().Add(-fullHealInterval - time.Minute)); err != nil {
		t.Fatal(err)
	}

	restarted := newTestHealer(t, f)
	if err := restarted.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if st := restarted.Status(); st.LastFullStarted == nil {
		t.Fatal("the full pass due since before the restart did not run")
	}
}

func TestHealerKeepsADegradedChunkWhosePiecesAreAllOffline(t *testing.T) {
	f := setupDriveSet(t, 4, 2)
	h := newTestHealer(t, f)

	id := chunkID(ChunkLayoutV3, ChunkLayoutV3.digest(ecTestBody(ecTestChunkSize, 89)))
	order := f.store.placement(id)

	parked := f.takeDriveAway(t, order[0])
	ids := mustIngest(t, ecTestBody(ecTestChunkSize, 89))
	if ids[0] != id {
		t.Fatalf("chunk id = %s, want %s", ids[0], id)
	}
	UnpinChunks(ids)
	defer PinChunks(ids)
	assertDegraded(t, 1)

	if err := os.Rename(parked, f.drives[order[0]]); err != nil {
		t.Fatal(err)
	}
	for _, i := range order[1:] {
		f.takeDriveAway(t, i)
	}
	f.store.set.Probe()

	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	assertDegraded(t, 1)
}
