package cluster

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zeebo/blake3"
	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

var quorumTestSecret = []byte("quorum-test-secret-0123456789abcd")

type chunkPeer struct {
	id   NodeID
	addr string

	mu      sync.Mutex
	chunks  map[string][]byte
	touched map[string]int
}

func startChunkPeer(t *testing.T, id NodeID) *chunkPeer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen %s: %v", id, err)
	}

	peer := &chunkPeer{id: id, addr: ln.Addr().String(), chunks: map[string][]byte{}, touched: map[string]int{}}

	srv := rpc.NewServer(New(Config{NodeID: id, Listen: peer.addr, Secret: quorumTestSecret, HeartbeatMS: 60000}))
	srv.Chunks = peer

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

func (p *chunkPeer) PutChunk(hash string, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.chunks[hash] = append([]byte(nil), payload...)
	return nil
}

func (p *chunkPeer) OpenChunk(hash string) (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, ok := p.chunks[hash]
	if !ok {
		return nil, storage.ErrChunkNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (p *chunkPeer) HasChunk(hash string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.chunks[hash]
	return ok, nil
}

func (p *chunkPeer) TouchChunk(hash string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.chunks[hash]
	if ok {
		p.touched[hash]++
	}
	return ok, nil
}

func (p *chunkPeer) DeleteChunkReplica(hash string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.chunks, hash)
	return nil
}

func (p *chunkPeer) has(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.chunks[key]
	return ok
}

func (p *chunkPeer) touches(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.touched[key]
}

type quorumNode struct {
	id   NodeID
	addr string
	down bool
}

func quorumTestStore(t *testing.T, ecData, ecParity int, nodes ...quorumNode) *ClusteredChunkStore {
	t.Helper()
	loadTestServerConfig(t)

	c := New(Config{NodeID: "self", Listen: "127.0.0.1:1", Secret: quorumTestSecret, HeartbeatMS: 60000, ECData: ecData, ECParity: ecParity})

	layout := []LayoutNode{{ID: "self", Addr: "127.0.0.1:1", Capacity: 1000}}
	now := time.Now()

	c.mu.Lock()
	for _, n := range nodes {
		status := StatusActive
		if n.down {
			status = StatusDown
		}
		c.view.Nodes[n.id] = NodeState{ID: n.id, Addr: n.addr, Status: status, LastSeen: now}
		layout = append(layout, LayoutNode{ID: n.id, Addr: n.addr, Capacity: 1000})
	}
	c.layout = &Layout{Version: 1, Nodes: layout}
	c.layoutV = 1
	c.mu.Unlock()

	pool := NewConnPool("self", quorumTestSecret, c.NodeAddr)
	t.Cleanup(pool.Close)
	return NewClusteredChunkStore(c, pool)
}

func peerNode(p *chunkPeer) quorumNode {
	return quorumNode{id: p.id, addr: p.addr}
}

func unreachableNode(t *testing.T, id NodeID) quorumNode {
	return quorumNode{id: id, addr: freeAddrRuntime(t)}
}

func quorumTestPayload(hash string) []byte {
	return quorumTestPayloads[hash]
}

var quorumTestPayloads = map[string][]byte{}

func quorumTestHash(seed int) string {
	payload := bytes.Repeat([]byte(fmt.Sprintf("chunk-%d;", seed)), 512)
	sum := blake3.Sum256(payload)
	hash := hex.EncodeToString(sum[:])
	quorumTestPayloads[hash] = payload
	return hash
}

func ownedBy(cs *ClusteredChunkStore, id NodeID, hash string) bool {
	for _, owner := range cs.replicatedOwners(hash) {
		if owner == id {
			return true
		}
	}
	return false
}

func hashOwnedBy(t *testing.T, cs *ClusteredChunkStore, ids ...NodeID) string {
	t.Helper()
	for seed := 0; seed < 256; seed++ {
		hash := quorumTestHash(seed)
		all := true
		for _, id := range ids {
			all = all && ownedBy(cs, id, hash)
		}
		if all {
			return hash
		}
	}
	t.Fatalf("no hash owned by %v", ids)
	return ""
}

func TestReplicatedPutStoresEveryOwnerBeforeAck(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	cs := quorumTestStore(t, 0, 0, peerNode(a), peerNode(b))

	hash := hashOwnedBy(t, cs, "a", "b")
	if err := cs.PutRaw(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if !a.has(hash) || !b.has(hash) {
		t.Fatalf("copies a=%v b=%v, want both", a.has(hash), b.has(hash))
	}
}

func TestReplicatedPutFailsWhenAnOwnerCannotStore(t *testing.T) {
	cs := quorumTestStore(t, 0, 0, unreachableNode(t, "a"))

	hash := quorumTestHash(1)
	err := cs.PutRaw(hash, quorumTestPayload(hash))
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("put with one reachable owner: err=%v, want ErrDrivesUnavailable", err)
	}
}

func TestReplicatedPutRefusesSingleAliveNodeInMultiNodeCluster(t *testing.T) {
	a := startChunkPeer(t, "a")
	node := peerNode(a)
	node.down = true
	cs := quorumTestStore(t, 0, 0, node)

	hash := quorumTestHash(2)
	err := cs.PutRaw(hash, quorumTestPayload(hash))
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("put with peer down: err=%v, want ErrDrivesUnavailable", err)
	}
	if ok, _ := (storage.LocalChunkStore{}).Exists(hash); ok {
		t.Fatalf("a refused write left a local copy")
	}
}

func TestReplicatedPutOnSingleNodeClusterKeepsOneCopy(t *testing.T) {
	cs := quorumTestStore(t, 0, 0)

	hash := quorumTestHash(3)
	if err := cs.PutRaw(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if ok, _ := (storage.LocalChunkStore{}).Exists(hash); !ok {
		t.Fatalf("local copy missing")
	}
}

func TestErasureCodedPutRequiresOneShardBeyondData(t *testing.T) {
	a := startChunkPeer(t, "a")
	cs := quorumTestStore(t, 2, 2, peerNode(a), unreachableNode(t, "b"), unreachableNode(t, "c"))

	hash := quorumTestHash(4)
	err := cs.PutRaw(hash, quorumTestPayload(hash))
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("put with 2 of 4 shards: err=%v, want ErrDrivesUnavailable", err)
	}
}

func TestErasureCodedPutAcksWithOneOwnerDown(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	cs := quorumTestStore(t, 2, 2, peerNode(a), peerNode(b), unreachableNode(t, "c"))

	hash := quorumTestHash(5)
	payload := quorumTestPayload(hash)
	if err := cs.PutRaw(hash, payload); err != nil {
		t.Fatalf("put with 3 of 4 shards: %v", err)
	}
	assertReadsBack(t, cs, hash, payload)
}

func TestReuseRestoresReplicatedQuorum(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	cs := quorumTestStore(t, 0, 0, peerNode(a), peerNode(b))

	hash := hashOwnedBy(t, cs, "a", "b")
	if err := a.PutChunk(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := cs.Reuse(hash); err != nil {
		t.Fatalf("reuse: %v", err)
	}
	if !b.has(hash) {
		t.Fatalf("reuse left the chunk with a single copy")
	}
	if a.touches(hash) == 0 {
		t.Fatalf("reuse did not touch the surviving copy")
	}
}

func TestReuseTouchesEveryCopyWhenQuorumHolds(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	cs := quorumTestStore(t, 0, 0, peerNode(a), peerNode(b))

	hash := hashOwnedBy(t, cs, "a", "b")
	if err := cs.PutRaw(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("put: %v", err)
	}

	if err := cs.Reuse(hash); err != nil {
		t.Fatalf("reuse: %v", err)
	}
	if a.touches(hash) != 1 || b.touches(hash) != 1 {
		t.Fatalf("touches a=%d b=%d, want 1 each", a.touches(hash), b.touches(hash))
	}
}

func TestReuseFailsWhenQuorumCannotBeRestored(t *testing.T) {
	cs := quorumTestStore(t, 0, 0, unreachableNode(t, "a"))

	hash := quorumTestHash(6)
	if err := (storage.LocalChunkStore{}).PutRaw(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("seed: %v", err)
	}

	err := cs.Reuse(hash)
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("reuse with one reachable owner: err=%v, want ErrDrivesUnavailable", err)
	}
}

func TestReuseRestoresErasureCodedQuorum(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	c := startChunkPeer(t, "c")
	cs := quorumTestStore(t, 2, 2, peerNode(a), peerNode(b), peerNode(c))
	peers := map[NodeID]*chunkPeer{"a": a, "b": b, "c": c}

	hash := quorumTestHash(7)
	payload := quorumTestPayload(hash)
	if err := cs.PutRaw(hash, payload); err != nil {
		t.Fatalf("put: %v", err)
	}

	owners := cs.shardOwners(cs.cl.Geometry(), hash)
	dropped := 0
	for i, owner := range owners {
		if peer, ok := peers[owner]; ok && dropped < 2 {
			_ = peer.DeleteChunkReplica(ec.ShardKey(hash, i))
			dropped++
		}
	}

	if err := cs.Reuse(hash); err != nil {
		t.Fatalf("reuse: %v", err)
	}

	present := 0
	for i, owner := range owners {
		key := ec.ShardKey(hash, i)
		if peer, ok := peers[owner]; ok && peer.has(key) {
			present++
		}
		if ok, _ := (storage.LocalChunkStore{}).Exists(key); owner == "self" && ok {
			present++
		}
	}
	if present < 3 {
		t.Fatalf("reuse left %d shards, want at least 3", present)
	}
	assertReadsBack(t, cs, hash, payload)
}

func assertReadsBack(t *testing.T, cs *ClusteredChunkStore, hash string, want []byte) {
	t.Helper()
	rc, err := cs.OpenRaw(hash)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("read back %d bytes, want %d", len(got), len(want))
	}
}

func TestReuseNeverCopiesADamagedCopy(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	cs := quorumTestStore(t, 0, 0, peerNode(a), peerNode(b))

	hash := hashOwnedBy(t, cs, "a", "b")
	damaged := bytes.Clone(quorumTestPayload(hash))
	damaged[0] ^= 0xff
	if err := a.PutChunk(hash, damaged); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := cs.Reuse(hash); err == nil {
		t.Fatal("reuse restored quorum from a damaged copy")
	}
	if b.has(hash) {
		t.Fatal("reuse copied a damaged copy to b")
	}
}

func TestReplicatedReadFindsAChunkOnAFormerOwner(t *testing.T) {
	a := startChunkPeer(t, "a")
	b := startChunkPeer(t, "b")
	c := startChunkPeer(t, "c")
	cs := quorumTestStore(t, 0, 0, peerNode(a), peerNode(b), peerNode(c))

	hash := hashOwnedBy(t, cs, "a", "b")
	if err := c.PutChunk(hash, quorumTestPayload(hash)); err != nil {
		t.Fatalf("seed c: %v", err)
	}

	rc, err := cs.OpenRaw(hash)
	if err != nil {
		t.Fatalf("read a chunk only a former owner holds: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, quorumTestPayload(hash)) {
		t.Fatal("read back a different chunk")
	}
}

func TestErasureCodedReadFindsShardsOnFormerOwners(t *testing.T) {
	peers := map[NodeID]*chunkPeer{}
	var nodes []quorumNode
	for _, id := range []NodeID{"a", "b", "c", "d", "e"} {
		peers[id] = startChunkPeer(t, id)
		nodes = append(nodes, peerNode(peers[id]))
	}
	cs := quorumTestStore(t, 2, 2, nodes...)

	hash := quorumTestHash(7)
	enc, err := encoderFor(cs.cl.Geometry())
	if err != nil {
		t.Fatal(err)
	}
	shards, err := enc.Encode(quorumTestPayload(hash))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	owners := cs.shardOwners(cs.cl.Geometry(), hash)
	var spare NodeID
	for id := range peers {
		if !slices.Contains(owners, id) {
			spare = id
		}
	}
	for i := range 2 {
		if err := peers[spare].PutChunk(ec.ShardKey(hash, i), shards[i]); err != nil {
			t.Fatalf("seed shard %d: %v", i, err)
		}
	}

	rc, err := cs.OpenRaw(hash)
	if err != nil {
		t.Fatalf("read shards only a former owner holds: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, quorumTestPayload(hash)) {
		t.Fatal("read back a different chunk")
	}
}

func TestChunkReadReportsAnUnreachableOwnerOverAMissingChunk(t *testing.T) {
	unreachable := errors.New("reach peer-a: connection refused")
	missing := fmt.Errorf("shard: %w", storage.ErrChunkNotFound)

	tests := []struct {
		name string
		errs []error
		want error
	}{
		{name: "missing then unreachable", errs: []error{missing, unreachable}, want: unreachable},
		{name: "unreachable then missing", errs: []error{unreachable, missing}, want: unreachable},
		{name: "missing everywhere", errs: []error{missing, missing}, want: missing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got error
			for _, err := range tt.errs {
				got = moreTellingReadError(got, err)
			}
			if got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
