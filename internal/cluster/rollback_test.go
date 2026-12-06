package cluster

import (
	"context"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

func startRollbackTestCluster(t *testing.T) *purgeTestCluster {
	t.Helper()
	setupWALDB(t)
	pc := startPurgeTestCluster(t)
	pc.runtime.metadata = newMetadataReplica(pc.clock.Now)
	pc.log.onRollback = func() error { return pc.runtime.enterRestore(0) }
	return pc
}

func localWALSeq(t *testing.T) uint64 {
	t.Helper()
	seq, err := currentWALSeq(database.LocalStore())
	if err != nil {
		t.Fatalf("read the metadata log sequence: %v", err)
	}
	return seq
}

func assertRestoring(t *testing.T, rt *Runtime, want bool) {
	t.Helper()
	restored, err := database.LocalStore().Exist([]byte(metadataRestoredKey))
	if err != nil {
		t.Fatalf("read the metadata restore marker: %v", err)
	}
	if restored != want || rt.metadata.restoring.Load() != want {
		t.Fatalf("metadata restoring = %v (marker %v), want %v", rt.metadata.restoring.Load(), restored, want)
	}
}

func TestBootDetectsADiskRolledBackBehindTheMetadataLogPeersSaw(t *testing.T) {
	pc := startRollbackTestCluster(t)
	seen := localWALSeq(t) + 50
	pc.peers["a"].marks = &rpc.ObservedMarks{MetadataLogSeq: seen}

	if err := pc.runtime.SyncBeforeServing(context.Background()); err != nil {
		t.Fatalf("sync before serving: %v", err)
	}

	assertRestoring(t, pc.runtime, true)
	if got := localWALSeq(t); got < seen {
		t.Fatalf("metadata log sequence %d, want past %d so peers do not skip new entries", got, seen)
	}
	if pc.log.restoring.Load() {
		t.Fatal("the settings were not resynchronised from a peer")
	}
}

func TestBootDetectsADiskRolledBackBehindTheSettingsLogPeersPulled(t *testing.T) {
	pc := startRollbackTestCluster(t)
	pc.log.openedEpoch, pc.log.openedSeq = 42, 7
	pc.peers["b"].marks = &rpc.ObservedMarks{LogEpoch: 42, LogSeq: 10}

	if err := pc.runtime.SyncBeforeServing(context.Background()); err != nil {
		t.Fatalf("sync before serving: %v", err)
	}
	assertRestoring(t, pc.runtime, true)
}

func TestBootTrustsADiskNoPeerSawAhead(t *testing.T) {
	pc := startRollbackTestCluster(t)
	pc.log.openedEpoch, pc.log.openedSeq = 42, 7
	pc.peers["a"].marks = &rpc.ObservedMarks{MetadataLogSeq: localWALSeq(t), LogEpoch: 42, LogSeq: 7}
	pc.peers["b"].marks = &rpc.ObservedMarks{LogEpoch: 43, LogSeq: 10}

	if err := pc.runtime.SyncBeforeServing(context.Background()); err != nil {
		t.Fatalf("sync before serving: %v", err)
	}
	assertRestoring(t, pc.runtime, false)
}

func TestAPullPastTheLogTurnsTheNodeIntoARestoredOne(t *testing.T) {
	pc := startRollbackTestCluster(t)
	mustPut(t, pc.log, "s3key:k", "v")

	_, err := pc.log.pull(&rpc.ReplicationLogRequest{NodeId: "a", Epoch: pc.log.epoch, AfterSeq: pc.log.lastSeq + 5})
	if !errors.Is(err, errReplicationRestoring) {
		t.Fatalf("pull past the log: %v, want %v", err, errReplicationRestoring)
	}
	if !pc.log.restoring.Load() {
		t.Fatal("the settings log serves on after a peer saw it ahead")
	}
	assertRestoring(t, pc.runtime, true)
}

func TestHeartbeatsRecordTheHighestMetadataLogSequence(t *testing.T) {
	pc := startRollbackTestCluster(t)
	c := pc.runtime.Cluster

	c.OnHeartbeat(&rpc.Heartbeat{NodeId: "a", MetadataLogSeq: 40})
	c.OnHeartbeat(&rpc.Heartbeat{NodeId: "a", MetadataLogSeq: 12})

	marks, err := replicationService{rt: pc.runtime}.ObservedMarks("a")
	if err != nil {
		t.Fatalf("observed marks: %v", err)
	}
	if marks.MetadataLogSeq != 40 {
		t.Fatalf("recorded sequence %d, want 40", marks.MetadataLogSeq)
	}

	c.walSeen = walSeen{}
	if seq, err := c.walSeen.get(database.LocalStore(), "a"); err != nil || seq != 40 {
		t.Fatalf("sequence after a restart = %d, %v; want 40 kept on disk", seq, err)
	}
}
