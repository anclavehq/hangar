package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

func restoreBackupTakenBeforeARevocation(t *testing.T, clock *manualClock) (restored, peer *replicationLog) {
	t.Helper()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "secret")
	pullAll(t, a, b)
	backup := checkpoint(t, db)

	clock.advance(time.Second)
	mustDelete(t, b, "s3key:k")
	pullAll(t, b, a)
	assertAbsent(t, a, "s3key:k")

	clock.advance(5 * DefaultLogRetention)

	if err := ForgetReplicationEpoch(backup, ""); err != nil {
		t.Fatalf("forget replication epoch: %v", err)
	}
	restored = attachTestLog(t, reopenCheckpoint(t, backup), "a", clock)
	assertValue(t, restored, "s3key:k", "secret")
	if !restored.restoring.Load() {
		t.Fatal("the restored store does not wait for a resync before serving")
	}
	return restored, b
}

func TestOldBackupDoesNotResurrectALongRevokedKey(t *testing.T) {
	clock := newManualClock()
	restored, b := restoreBackupTakenBeforeARevocation(t, clock)

	if !pullAll(t, restored, b) {
		t.Fatal("b resumed from the restored log instead of resynchronising")
	}
	resyncAll(t, restored, b)
	assertAbsent(t, b, "s3key:k")
}

func TestRestoredStoreDropsWhatItsPeerDeletedSinceTheBackup(t *testing.T) {
	clock := newManualClock()
	restored, b := restoreBackupTakenBeforeARevocation(t, clock)

	resyncAll(t, b, restored)
	assertAbsent(t, restored, "s3key:k")

	if !pullAll(t, restored, b) {
		t.Fatal("b resumed from the restored log instead of resynchronising")
	}
	resyncAll(t, restored, b)
	assertAbsent(t, b, "s3key:k")
}

func TestUncleanRestartDoesNotReissueSequencesPeersPulled(t *testing.T) {
	clock := newManualClock()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "v")
	lostTail := checkpoint(t, db)
	mustPut(t, a, "s3key:x", "v")
	mustPut(t, a, "s3key:y", "v")
	pullAll(t, a, b)

	crashed := attachTestLog(t, reopenCheckpoint(t, lostTail), "a", clock)
	mustDelete(t, crashed, "s3key:k")
	mustPut(t, crashed, "s3key:z1", "v")
	mustPut(t, crashed, "s3key:z2", "v")

	if pullAll(t, crashed, b) {
		resyncAll(t, crashed, b)
	}
	assertAbsent(t, b, "s3key:k")
	assertValue(t, b, "s3key:z1", "v")
	assertValue(t, b, "s3key:z2", "v")
}

func TestCleanCloseKeepsTheEpoch(t *testing.T) {
	clock := newManualClock()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	mustPut(t, a, "s3key:k", "v")

	if err := a.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened := attachTestLog(t, db, "a", clock)
	if reopened.epoch != a.epoch {
		t.Fatal("a clean close rotated the epoch")
	}

	crashed := attachTestLog(t, db, "a", clock)
	if crashed.epoch == reopened.epoch {
		t.Fatal("an open without a clean close kept the epoch")
	}
}

func TestRestoredStoreServesNothingUntilItResynchronises(t *testing.T) {
	clock := newManualClock()
	restored, _ := restoreBackupTakenBeforeARevocation(t, clock)
	host := startTestRuntime(t, "self", testSecret(0x32))
	service := replicationService{rt: &Runtime{replication: restored, Cluster: host.Cluster}}

	if _, err := service.PullLog(&rpc.ReplicationLogRequest{NodeId: "self"}); !errors.Is(err, errReplicationRestoring) {
		t.Fatalf("pull from a restored store: %v, want %v", err, errReplicationRestoring)
	}
	if err := service.Snapshot("", func(*rpc.ReplicationSnapshotChunk) error { return nil }); !errors.Is(err, errReplicationRestoring) {
		t.Fatalf("snapshot of a restored store: %v, want %v", err, errReplicationRestoring)
	}

	if err := restored.finishRestore(); err != nil {
		t.Fatalf("finish restore: %v", err)
	}
	if _, err := service.PullLog(&rpc.ReplicationLogRequest{NodeId: "self"}); err != nil {
		t.Fatalf("pull after the resync: %v", err)
	}
	if _, err := service.PullLog(&rpc.ReplicationLogRequest{NodeId: "stranger"}); !errors.Is(err, errUnknownReplicationPeer) {
		t.Fatalf("pull from a node outside the layout: %v, want %v", err, errUnknownReplicationPeer)
	}
	if found, err := restored.db.Exist([]byte(restoredKey)); err != nil || found {
		t.Fatalf("restore marker left after the resync (found %v, %v)", found, err)
	}
}

func TestSyncBeforeServingWaitsForAResync(t *testing.T) {
	secret := testSecret(0x31)

	tests := []struct {
		name       string
		resyncWait time.Duration
		want       error
	}{
		{name: "waits until stopped by default", want: context.DeadlineExceeded},
		{name: "serves once the resync wait has passed", resyncWait: 10 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := startTestRuntime(t, "self", secret)
			nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: "unreachable", Addr: freeAddrRuntime(t)}}
			if err := rt.Cluster.AdoptLayout(signedLayout(secret, 2, nodes...)); err != nil {
				t.Fatalf("adopt layout: %v", err)
			}
			rt.resyncWait = tt.resyncWait

			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			if err := rt.SyncBeforeServing(ctx); !errors.Is(err, tt.want) {
				t.Fatalf("sync before serving: %v, want %v", err, tt.want)
			}
		})
	}
}

func TestTruncationDuringAPullNeverSkipsEntries(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:1", "v")
	mustPut(t, a, "s3key:2", "v")
	clock.advance(time.Hour)

	a.afterPullOpen = func() {
		a.afterPullOpen = nil
		if err := a.truncate(clock.Now(), time.Minute, []NodeID{"a", "b"}); err != nil {
			t.Errorf("truncate: %v", err)
		}
	}
	if !pullAll(t, a, b) {
		t.Fatal("b resumed below the floor truncation moved during its pull")
	}
	if a.floor != 2 {
		t.Fatalf("floor %d, want the truncation to have run during the pull", a.floor)
	}

	resyncAll(t, a, b)
	assertValue(t, b, "s3key:1", "v")
	assertValue(t, b, "s3key:2", "v")
}
