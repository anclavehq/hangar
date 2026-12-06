package cluster

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

type recordingBackupWriter struct {
	failStage bool

	mu        sync.Mutex
	staged    int
	written   []string
	discarded []string
}

func (w *recordingBackupWriter) Stage() (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failStage {
		return "", errors.New("disk full")
	}
	w.staged++
	return "staging", nil
}

func (w *recordingBackupWriter) Write(staging, dir, cut, node string) (*rpc.BackupReport, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.written = append(w.written, staging+" "+dir+" "+cut+" "+node)
	return &rpc.BackupReport{Dir: dir}, nil
}

func (w *recordingBackupWriter) Discard(staging string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.discarded = append(w.discarded, staging)
}

func backupStep(t *testing.T, b *clusterBackup, cut string, phase rpc.BackupPhase, dir string) error {
	t.Helper()
	_, err := b.Step(&rpc.BackupStep{Cut: cut, Phase: phase, Dir: dir})
	return err
}

func TestClusterBackupStepsRunInOrderForOneBackupAtATime(t *testing.T) {
	writer := &recordingBackupWriter{}
	b := &clusterBackup{writer: writer, self: "node-a"}

	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_STAGE, ""); !errors.Is(err, errBackupUnknown) {
		t.Fatalf("stage before hold: %v", err)
	}
	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_HOLD, ""); err != nil {
		t.Fatal(err)
	}
	if !b.deletesHeld() {
		t.Fatal("hold does not pause deletions")
	}
	if err := backupStep(t, b, "cut-2", rpc.BackupPhase_BACKUP_HOLD, ""); !errors.Is(err, ErrBackupBusy) {
		t.Fatalf("second backup during the first: %v", err)
	}

	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_STAGE, ""); err != nil {
		t.Fatal(err)
	}
	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_RELEASE, ""); err != nil {
		t.Fatal(err)
	}
	if b.deletesHeld() {
		t.Fatal("release keeps deletions paused")
	}
	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_WRITE, "/backups"); err != nil {
		t.Fatal(err)
	}

	want := "staging " + filepath.Join("/backups", "node-a") + " cut-1 node-a"
	if writer.staged != 1 || len(writer.written) != 1 || writer.written[0] != want {
		t.Fatalf("staged %d, written %v, want %q", writer.staged, writer.written, want)
	}
	if err := backupStep(t, b, "cut-2", rpc.BackupPhase_BACKUP_HOLD, ""); err != nil {
		t.Fatalf("next backup after the write: %v", err)
	}
}

func TestClusterBackupAbortDropsTheStagedCopy(t *testing.T) {
	writer := &recordingBackupWriter{}
	b := &clusterBackup{writer: writer, self: "node-a"}

	for _, phase := range []rpc.BackupPhase{rpc.BackupPhase_BACKUP_HOLD, rpc.BackupPhase_BACKUP_STAGE, rpc.BackupPhase_BACKUP_ABORT} {
		if err := backupStep(t, b, "cut-1", phase, ""); err != nil {
			t.Fatalf("%s: %v", phase, err)
		}
	}
	if len(writer.discarded) != 1 || b.deletesHeld() {
		t.Fatalf("discarded %v, deletions held %v", writer.discarded, b.deletesHeld())
	}
	if err := backupStep(t, b, "cut-1", rpc.BackupPhase_BACKUP_WRITE, "/backups"); !errors.Is(err, errBackupUnknown) {
		t.Fatalf("write after abort: %v", err)
	}
}

func TestClusterBackupHoldPausesChunkDeletions(t *testing.T) {
	rt := startTestRuntime(t, "self", testSecret(0x41))
	if err := rt.backup.hold("cut-1"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); !errors.Is(err, errBackupHoldsDeletes) {
		t.Fatalf("anti-entropy during a backup hold: %v", err)
	}
	if _, err := (&clusterGC{rt: rt}).Sweep("gc-1", nil, nil, false); !errors.Is(err, errBackupHoldsDeletes) {
		t.Fatalf("garbage collection sweep during a backup hold: %v", err)
	}
}

func TestClusterBackupNeedsAnAbsoluteDirectory(t *testing.T) {
	rt := startTestRuntime(t, "self", testSecret(0x42))
	for _, dir := range []string{"", "relative/dir"} {
		if _, err := rt.BackupCluster(context.Background(), dir); !errors.Is(err, ErrBackupNoDir) {
			t.Fatalf("backup into %q: %v", dir, err)
		}
	}
}

func TestNodesRestoredFromOneBackupServeEachOther(t *testing.T) {
	clock := newManualClock()
	restored, _ := restoreBackupTakenBeforeARevocation(t, clock)
	host := startTestRuntime(t, "self", testSecret(0x43))
	rt := &Runtime{replication: restored, Cluster: host.Cluster}
	cut := "cut-1"
	rt.restoreCut.Store(&cut)
	service := replicationService{rt: rt}
	send := func(*rpc.ReplicationSnapshotChunk) error { return nil }

	if err := service.Snapshot("cut-1", send); err != nil {
		t.Fatalf("snapshot for a node restored from the same backup: %v", err)
	}
	for _, other := range []string{"", "cut-2"} {
		if err := service.Snapshot(other, send); !errors.Is(err, errReplicationRestoring) {
			t.Fatalf("snapshot for restore cut %q: %v, want %v", other, err, errReplicationRestoring)
		}
	}

	setupWALDB(t)
	replica := newMetadataReplica(time.Now)
	replica.restoring.Store(true)
	metadata := metadataService{replica: replica, sameRestoreCut: rt.sameRestoreCut}
	if _, err := metadata.MetadataVersion("b", "k", "cut-1"); err != nil {
		t.Fatalf("metadata version for the same backup: %v", err)
	}
	if _, err := metadata.MetadataVersion("b", "k", ""); !errors.Is(err, errMetadataRestoring) {
		t.Fatalf("metadata version for a live node: %v, want %v", err, errMetadataRestoring)
	}
}

func (w *recordingBackupWriter) record() (staged int, written, discarded []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.staged, slices.Clone(w.written), slices.Clone(w.discarded)
}

func backupTestCluster(t *testing.T, failing NodeID) (*Runtime, *recordingBackupWriter, []*fakePeer) {
	t.Helper()
	secret := testSecret(0x44)
	rt := startTestRuntime(t, "self", secret)
	self := &recordingBackupWriter{}
	rt.SetBackupWriter(self)

	peers := []*fakePeer{startFakePeer(t, "peer-a", secret), startFakePeer(t, "peer-b", secret)}
	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}}
	for _, p := range peers {
		nodes = append(nodes, LayoutNode{ID: p.id, Addr: p.addr})
		if p.id == failing {
			p.backup.writer.(*recordingBackupWriter).failStage = true
		}
	}
	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 2, nodes...)); err != nil {
		t.Fatalf("adopt layout: %v", err)
	}
	markPeersActive(rt, peers...)
	return rt, self, peers
}

func TestClusterBackupWritesEveryMemberUnderItsId(t *testing.T) {
	rt, self, peers := backupTestCluster(t, "")

	nodes, err := rt.BackupCluster(t.Context(), "/backups/today")
	if err != nil {
		t.Fatalf("cluster backup: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("backed up %d nodes, want 3", len(nodes))
	}

	writers := map[NodeID]*recordingBackupWriter{"self": self}
	for _, p := range peers {
		writers[p.id] = p.backup.writer.(*recordingBackupWriter)
		if p.backup.deletesHeld() {
			t.Fatalf("%s still holds its deletions", p.id)
		}
	}
	var cut string
	for id, w := range writers {
		staged, written, _ := w.record()
		if staged != 1 || len(written) != 1 {
			t.Fatalf("%s staged %d and wrote %v", id, staged, written)
		}
		fields := strings.Fields(written[0])
		if fields[1] != filepath.Join("/backups/today", string(id)) || fields[3] != string(id) {
			t.Fatalf("%s wrote %q", id, written[0])
		}
		if cut != "" && fields[2] != cut {
			t.Fatalf("%s wrote cut %s, another node wrote %s", id, fields[2], cut)
		}
		cut = fields[2]
	}
}

func TestClusterBackupAbortsOnEveryMemberWhenOneFails(t *testing.T) {
	rt, self, peers := backupTestCluster(t, "peer-b")

	if _, err := rt.BackupCluster(t.Context(), "/backups/today"); err == nil {
		t.Fatal("a cluster backup succeeded with a member that could not stage")
	}

	healthy := peers[0].backup.writer.(*recordingBackupWriter)
	for id, w := range map[NodeID]*recordingBackupWriter{"self": self, peers[0].id: healthy} {
		_, written, discarded := w.record()
		if len(written) != 0 || len(discarded) != 1 {
			t.Fatalf("%s wrote %v and discarded %v", id, written, discarded)
		}
	}
	for _, b := range []*clusterBackup{rt.backup, peers[0].backup, peers[1].backup} {
		if b.deletesHeld() {
			t.Fatalf("%s still holds its deletions after the abort", b.self)
		}
		if err := b.hold("next"); err != nil {
			t.Fatalf("%s refuses the next backup: %v", b.self, err)
		}
	}
}

func TestClusterBackupNeedsEveryMemberUp(t *testing.T) {
	rt, self, peers := backupTestCluster(t, "")
	rt.Cluster.mu.Lock()
	down := rt.Cluster.view.Nodes[peers[1].id]
	down.Status = StatusDown
	rt.Cluster.view.Nodes[peers[1].id] = down
	rt.Cluster.mu.Unlock()

	if _, err := rt.BackupCluster(t.Context(), "/backups/today"); !errors.Is(err, ErrMembersAbsent) {
		t.Fatalf("backup with a member down: %v, want %v", err, ErrMembersAbsent)
	}
	if staged, _, _ := self.record(); staged != 0 || rt.backup.deletesHeld() {
		t.Fatalf("staged %d, deletions held %v", staged, rt.backup.deletesHeld())
	}
}

func TestRestoredNodeResyncsFromALivePeerBeforeOneRestoredWithIt(t *testing.T) {
	tests := []struct {
		name         string
		liveRestored bool
		want         uint64
	}{
		{name: "a live peer answers", want: 6},
		{name: "every peer restored from the same backup", liveRestored: true, want: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := testSecret(0x45)
			rt := startTestRuntime(t, "self", secret)
			restored := startFakePeer(t, "peer-a", secret)
			live := startFakePeer(t, "peer-b", secret)
			nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: restored.id, Addr: restored.addr}, {ID: live.id, Addr: live.addr}}
			if err := rt.Cluster.AdoptLayout(signedLayout(secret, 3, nodes...)); err != nil {
				t.Fatalf("adopt v3: %v", err)
			}

			restored.restoredFrom = "cut-1"
			restored.holdLayout(signedLayout(secret, 3, nodes...), true)
			if tt.liveRestored {
				live.restoredFrom = "cut-1"
			}
			live.holdLayout(signedLayout(secret, 6, nodes...), true)

			cut := "cut-1"
			rt.restoreCut.Store(&cut)
			rt.replication.restoring.Store(true)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if !rt.resyncFromAnyPeer(ctx) {
				t.Fatal("no peer resynchronised the settings")
			}
			assertLayoutVersion(t, rt, tt.want)
		})
	}
}
