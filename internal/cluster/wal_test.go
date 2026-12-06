package cluster

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
)

func setupWALDB(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := database.Init(filepath.Join(dir, "store"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
}

func TestAppendAndScanWAL(t *testing.T) {
	setupWALDB(t)

	for i := 0; i < 5; i++ {
		if err := AppendWAL("put", "b", "k", []byte("v")); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	var got []uint64
	err := ScanWAL(0, 0, func(e *WALEntry) bool {
		got = append(got, e.Seq)
		return true
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("got %d entries", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("seq not monotonic: %v", got)
		}
	}
}

func TestScanWALAfterSeq(t *testing.T) {
	setupWALDB(t)

	for i := 0; i < 5; i++ {
		_ = AppendWAL("put", "b", "k", nil)
	}

	count := 0
	err := ScanWAL(2, 0, func(e *WALEntry) bool {
		if e.Seq <= 2 {
			t.Fatalf("got entry seq=%d which is <=2", e.Seq)
		}
		count++
		return true
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if count != 3 {
		t.Fatalf("count=%d want 3", count)
	}
}

func TestWALCursor(t *testing.T) {
	setupWALDB(t)
	if v, _ := GetWALCursor("a"); v != 0 {
		t.Fatalf("initial cursor=%d", v)
	}
	if err := SetWALCursor("a", 42); err != nil {
		t.Fatalf("set: %v", err)
	}
	if v, _ := GetWALCursor("a"); v != 42 {
		t.Fatalf("after set cursor=%d", v)
	}
}

func TestPurgeOldWAL(t *testing.T) {
	setupWALDB(t)

	if err := AppendWAL("put", "b", "k", nil); err != nil {
		t.Fatalf("append: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if err := AppendWAL("put", "b", "k2", nil); err != nil {
		t.Fatalf("append: %v", err)
	}
	purged, err := PurgeOldWAL(20 * time.Millisecond)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if purged != 1 {
		t.Fatalf("purged=%d want 1", purged)
	}
}

func startCatchUpPeer(t *testing.T, seed byte) (*Runtime, *fakePeer) {
	t.Helper()
	secret := testSecret(seed)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer", secret)
	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: peer.id, Addr: peer.addr}}
	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 1, nodes...)); err != nil {
		t.Fatalf("adopt layout: %v", err)
	}
	drainMetadataSyncNudge(rt)
	return rt, peer
}

func drainMetadataSyncNudge(rt *Runtime) bool {
	select {
	case <-rt.metadataSyncNudge:
		return true
	default:
		return false
	}
}

func TestCatchUpReplaysTheWholeLogPageByPage(t *testing.T) {
	rt, peer := startCatchUpPeer(t, 0x31)
	total := 2*WALCatchupSize + 17
	for seq := 1; seq <= total; seq++ {
		peer.holdWAL(uint64(seq))
	}

	if err := rt.catchUpFromPeer(context.Background(), peer.id); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	cursor, err := GetWALCursor(peer.id)
	if err != nil || cursor != uint64(total) {
		t.Fatalf("cursor after catch-up = %d, %v; want %d", cursor, err, total)
	}
	if drainMetadataSyncNudge(rt) {
		t.Fatal("a complete log asked for a full metadata sync")
	}
}

func TestCatchUpAsksForAFullSyncWhenTheLogLostEntries(t *testing.T) {
	rt, peer := startCatchUpPeer(t, 0x32)
	peer.holdWAL(5, 6, 7)

	if err := rt.catchUpFromPeer(context.Background(), peer.id); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	if !drainMetadataSyncNudge(rt) {
		t.Fatal("entries 1 to 4 were purged from the peer's log, but no full metadata sync was asked")
	}
	if cursor, _ := GetWALCursor(peer.id); cursor != 7 {
		t.Fatalf("cursor = %d, want 7", cursor)
	}
}
