package cluster

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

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
	kvOps     []*rpc.KVOp
	kvGate    chan struct{}
}

func startFakePeer(t *testing.T, id NodeID, secret []byte) *fakePeer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen %s: %v", id, err)
	}

	peer := &fakePeer{id: id, addr: ln.Addr().String(), chunks: map[string][]byte{}, layouts: map[uint64]*Layout{}}

	srv := rpc.NewServer(New(Config{NodeID: id, Listen: peer.addr, Secret: secret, HeartbeatMS: 60000}))
	srv.Chunks = peer
	srv.Layout = peer
	srv.KV = peer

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

func (p *fakePeer) receivedChunkPuts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.chunkPuts...)
}

func (p *fakePeer) chunk(hash string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, ok := p.chunks[hash]
	return data, ok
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

func (p *fakePeer) ReplicateKV(op *rpc.KVOp) error {
	p.mu.Lock()
	gate := p.kvGate
	p.mu.Unlock()

	if gate != nil {
		<-gate
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.kvOps = append(p.kvOps, op)
	return nil
}

func (p *fakePeer) receivedKVOps() []*rpc.KVOp {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*rpc.KVOp(nil), p.kvOps...)
}

func (p *fakePeer) BulkSync(_ [][]byte, fn func(key, value []byte) bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	for v, l := range p.layouts {
		data, err := json.Marshal(l)
		if err != nil {
			return err
		}
		if !fn(layoutKey(v), data) {
			return nil
		}
	}

	var pointer [8]byte
	binary.BigEndian.PutUint64(pointer[:], p.current)
	fn([]byte(layoutCurrentKey), pointer[:])
	return nil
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
