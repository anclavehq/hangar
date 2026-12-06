package cluster

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

type fakePeer struct {
	id   NodeID
	addr string

	mu        sync.Mutex
	chunks    map[string][]byte
	chunkPuts []string
	layouts   map[uint64]*Layout
	current   uint64
	log       [][]byte
	held      map[string]*rpc.HeldRecord
	marks     *rpc.ObservedMarks
	walLog    []WALEntry

	backup       *clusterBackup
	restoredFrom string
}

func startFakePeer(t *testing.T, id NodeID, secret []byte) *fakePeer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen %s: %v", id, err)
	}

	peer := &fakePeer{id: id, addr: ln.Addr().String(), chunks: map[string][]byte{}, layouts: map[uint64]*Layout{}}
	peer.backup = &clusterBackup{writer: &recordingBackupWriter{}, self: id}

	srv := rpc.NewServer(New(Config{NodeID: id, Listen: peer.addr, Secret: secret, HeartbeatMS: 60000}))
	srv.Chunks = peer
	srv.Layout = peer
	srv.Replication = peer
	srv.Catchup = peer
	srv.Backup = peer.backup

	mux := drpcmux.New()
	if err := rpc.DRPCRegisterCluster(mux, srv); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = drpcserver.New(mux).Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-done
	})
	return peer
}

func (p *fakePeer) PutChunk(hash string, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.chunks[hash] = append([]byte(nil), payload...)
	p.chunkPuts = append(p.chunkPuts, hash)
	return nil
}

func (p *fakePeer) receivedChunkPuts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.chunkPuts...)
}

func (p *fakePeer) OpenChunk(hash string) (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, ok := p.chunks[hash]
	if !ok {
		return nil, storage.ErrChunkNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (p *fakePeer) HasChunk(hash string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.chunks[hash]
	return ok, nil
}

func (p *fakePeer) TouchChunk(hash string) (bool, error) {
	return p.HasChunk(hash)
}

func (p *fakePeer) DeleteChunkReplica(hash string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.chunks, hash)
	return nil
}

func (p *fakePeer) chunk(hash string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, ok := p.chunks[hash]
	return data, ok
}

func (p *fakePeer) States(keys [][]byte) ([]*rpc.HeldRecord, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*rpc.HeldRecord, len(keys))
	for i, key := range keys {
		if held, ok := p.held[string(key)]; ok {
			out[i] = held
		} else {
			out[i] = &rpc.HeldRecord{}
		}
	}
	return out, nil
}

func (p *fakePeer) ObservedMarks(string) (*rpc.ObservedMarks, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.marks == nil {
		return &rpc.ObservedMarks{}, nil
	}
	return proto.Clone(p.marks).(*rpc.ObservedMarks), nil
}

func (p *fakePeer) hold(key string, held *rpc.HeldRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		p.held = map[string]*rpc.HeldRecord{}
	}
	p.held[key] = held
}

func (p *fakePeer) GetLayout(version uint64) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.layouts[version]
	if !ok {
		return nil, ErrLayoutNotFound
	}
	return json.Marshal(l)
}

const fakePeerEpoch = 1

func (p *fakePeer) appendEntry(t *testing.T, records ...*rpc.ReplicatedRecord) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()

	seq := uint64(len(p.log) + 1)
	entry := &rpc.ReplicationEntry{Seq: seq, Clock: clockAt(time.Now()) + seq, Origin: string(p.id), Epoch: fakePeerEpoch, Records: records}
	data, err := proto.Marshal(entry)
	if err != nil {
		t.Fatalf("encode entry: %v", err)
	}
	p.log = append(p.log, data)
}

func (p *fakePeer) PullLog(req *rpc.ReplicationLogRequest) (*rpc.ReplicationLogBatch, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	batch := &rpc.ReplicationLogBatch{Epoch: fakePeerEpoch, LastSeq: uint64(len(p.log))}
	after := req.AfterSeq
	if req.Epoch != fakePeerEpoch {
		after = 0
	}
	if after < uint64(len(p.log)) {
		batch.Entries = p.log[after:]
	}
	return batch, nil
}

func (p *fakePeer) Notify(*rpc.ReplicationNotice) {}

func (p *fakePeer) Snapshot(restoreCut string, send func(*rpc.ReplicationSnapshotChunk) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.restoredFrom != "" && p.restoredFrom != restoreCut {
		return errReplicationRestoring
	}

	versions := make([]uint64, 0, len(p.layouts))
	for v := range p.layouts {
		versions = append(versions, v)
	}
	slices.Sort(versions)

	chunk := &rpc.ReplicationSnapshotChunk{}
	for _, v := range versions {
		data, err := json.Marshal(p.layouts[v])
		if err != nil {
			return err
		}
		chunk.Records = append(chunk.Records, &rpc.SnapshotRecord{Key: layoutKey(v), Value: data})
	}

	var pointer [8]byte
	binary.BigEndian.PutUint64(pointer[:], p.current)
	chunk.Records = append(chunk.Records, &rpc.SnapshotRecord{Key: []byte(layoutCurrentKey), Value: pointer[:]})
	return send(chunk)
}

func (p *fakePeer) holdLayout(l *Layout, current bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.layouts[l.Version] = l
	if current {
		p.current = l.Version
	}
}

func startTestRuntime(t *testing.T, id NodeID, secret []byte) *Runtime {
	t.Helper()
	loadTestServerConfig(t)

	ctx, cancel := context.WithCancel(context.Background())
	rt, err := Start(ctx, Config{
		NodeID:      id,
		Listen:      freeAddrRuntime(t),
		Secret:      secret,
		HeartbeatMS: 60000,
	})
	if err != nil {
		cancel()
		t.Fatalf("start %s: %v", id, err)
	}
	t.Cleanup(func() {
		rt.Stop()
		cancel()
	})
	rt.SetEagerRebalanceEnabled(false)
	return rt
}

func signedLayout(secret []byte, version uint64, nodes ...LayoutNode) *Layout {
	l := &Layout{Version: version, Nodes: nodes}
	l.Sign(secret)
	return l
}

func markPeersActive(rt *Runtime, peers ...*fakePeer) {
	now := time.Now()
	rt.Cluster.mu.Lock()
	defer rt.Cluster.mu.Unlock()
	for _, p := range peers {
		rt.Cluster.view.Upsert(NodeState{ID: p.id, Addr: p.addr, Status: StatusActive, LastSeen: now})
	}
}

func (p *fakePeer) holdWAL(seqs ...uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, seq := range seqs {
		p.walLog = append(p.walLog, WALEntry{Seq: seq, Op: "put", Bucket: "b", Key: fmt.Sprintf("k%d", seq)})
	}
}

func (p *fakePeer) ReplicaCatchup(afterSeq uint64, fn func(*rpc.WALEntry) bool) error {
	p.mu.Lock()
	entries := append([]WALEntry(nil), p.walLog...)
	p.mu.Unlock()

	sent := 0
	for _, entry := range entries {
		if entry.Seq <= afterSeq || sent == WALCatchupSize {
			continue
		}
		payload, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		if !fn(&rpc.WALEntry{Seq: entry.Seq, OpType: entry.Op, Payload: payload}) {
			return nil
		}
		sent++
	}
	return nil
}
