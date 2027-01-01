package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

type servedLog struct {
	*handshakeImpl
	log *replicationLog
}

func (s *servedLog) PullReplicationLog(_ context.Context, req *rpc.ReplicationLogRequest) (*rpc.ReplicationLogBatch, error) {
	return s.log.pull(req)
}

func TestReplicationLogRefusesRecordsPeersCannotPull(t *testing.T) {
	source := openTestLog(t, "n2", newManualClock())

	err := source.db.Put([]byte("cors:big"), make([]byte, maxRecordBytes))
	if !errors.Is(err, errRecordTooLarge) {
		t.Fatalf("oversized record: %v, want errRecordTooLarge", err)
	}
	if stored, err := source.db.Exist([]byte("cors:big")); err != nil || stored {
		t.Fatalf("refused record stored = %v, %v", stored, err)
	}

	largest := make([]byte, maxRecordBytes-len("cors:big"))
	if err := source.db.Put([]byte("cors:big"), largest); err != nil {
		t.Fatalf("largest record: %v", err)
	}
	if err := source.db.Delete([]byte("s3key:revoked")); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	assertPeerPullsEverything(t, source, 2)
}

func TestPeerPullsOversizedRecordLoggedByAnOlderRelease(t *testing.T) {
	source := openTestLog(t, "n2", newManualClock())

	oversized := []*rpc.ReplicatedRecord{{Key: []byte("cors:big"), Value: make([]byte, 5<<20)}}
	ops, err := source.entryOps(nil, [][]*rpc.ReplicatedRecord{oversized}, entryPosition{epoch: source.epoch, first: source.lastSeq + 1, clock: source.clock.next()})
	if err != nil {
		t.Fatalf("encode entry: %v", err)
	}
	if err := source.db.ApplyBatchSilent(ops); err != nil {
		t.Fatalf("store entry: %v", err)
	}
	source.lastSeq++
	if err := source.db.Delete([]byte("s3key:revoked")); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	assertPeerPullsEverything(t, source, 2)
}

func assertPeerPullsEverything(t *testing.T, source *replicationLog, pulls int) {
	t.Helper()

	secret := testSecret(0x42)
	mux := drpcmux.New()
	impl := &servedLog{handshakeImpl: &handshakeImpl{secret: secret, peers: map[string]struct{}{"n1": {}}}, log: source}
	if err := rpc.DRPCRegisterCluster(mux, impl); err != nil {
		t.Fatalf("register: %v", err)
	}
	client, server := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = drpcserver.New(mux).ServeOne(ctx, server) }()

	conn, _, err := legacyDialer("n1", secret).Handshake(ctx, "", client)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	peer := rpc.NewDRPCClusterClient(conn)
	after := uint64(0)
	for range pulls {
		batch, err := peer.PullReplicationLog(ctx, &rpc.ReplicationLogRequest{Epoch: source.epoch, AfterSeq: after})
		if err != nil {
			t.Fatalf("pull after %d: %v", after, err)
		}
		after += uint64(len(batch.Entries))
	}
	if after != source.readableSeq() {
		t.Fatalf("peer stopped at sequence %d of %d", after, source.readableSeq())
	}
}

func TestReplicationSnapshotKeepsChunksUnderTheMessageLimit(t *testing.T) {
	source := openTestLog(t, "n1", newManualClock())
	small := bytes.Repeat([]byte("s"), snapshotChunkBytes-1000)
	for i := range 3 {
		if err := source.db.Put(fmt.Appendf(nil, "cors:b%d", 2*i), small); err != nil {
			t.Fatalf("small record: %v", err)
		}
		if err := source.db.Put(fmt.Appendf(nil, "cors:b%d", 2*i+1), make([]byte, maxRecordBytes-100)); err != nil {
			t.Fatalf("large record: %v", err)
		}
	}

	records := 0
	err := source.snapshot(func(chunk *rpc.ReplicationSnapshotChunk) error {
		size := 0
		for _, r := range chunk.Records {
			size += len(r.Key) + len(r.Value)
		}
		if size > maxRecordBytes {
			t.Errorf("a chunk carries %d bytes", size)
		}
		records += len(chunk.Records)
		return nil
	})
	if err != nil || records != 6 {
		t.Fatalf("snapshot sent %d records, %v", records, err)
	}
}
