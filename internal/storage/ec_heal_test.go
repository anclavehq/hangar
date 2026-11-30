package storage

import (
	"bytes"
	"context"
	"os"
	"slices"
	"testing"

	"github.com/sowahq/hangar/internal/storage/driveset"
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

func TestHealerRefillsAReplacementFoundAtStartup(t *testing.T) {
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
	if !h.Status().FullPassRequested && !h.full.Load() {
		t.Fatal("a replacement at startup did not request a full pass")
	}
	if err := h.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	assertAllPieces(t, f, ids, want)
}

func TestHealWithoutDriveSet(t *testing.T) {
	InstallHealer(nil)

	if _, err := RequestFullHeal(); err != ErrNoDriveSet {
		t.Fatalf("RequestFullHeal err = %v, want ErrNoDriveSet", err)
	}
	if _, err := CurrentHeal(); err != ErrNoDriveSet {
		t.Fatalf("CurrentHeal err = %v, want ErrNoDriveSet", err)
	}
}
