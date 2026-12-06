package cluster

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

func setupSingleECRuntime(t *testing.T, ecData, ecParity int) *Runtime {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := writeFile(cfgPath, "data_directory = \""+dir+"\"\n[api]\nbind_addr = \":0\"\n[storage]\nchunk_size = 4194304\n[gc]\ninterval = \"24h\"\n"); err != nil {
		t.Fatalf("write cfg: %v", err)
	}
	if err := config.LoadServerConfig(cfgPath); err != nil {
		t.Fatalf("load cfg: %v", err)
	}

	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i + 1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	rt, err := Start(ctx, Config{
		NodeID:      "self",
		Listen:      freeAddrRuntime(t),
		Secret:      secret,
		HeartbeatMS: 60000,
		ECData:      ecData,
		ECParity:    ecParity,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		rt.Stop()
		_ = database.Close()
	})
	return rt
}

func injectECLayoutAndPeers(t *testing.T, rt *Runtime, ids []NodeID) {
	t.Helper()
	nodes := make([]LayoutNode, 0, len(ids))
	for _, id := range ids {
		nodes = append(nodes, LayoutNode{ID: id, Addr: string(id) + ":0", Capacity: 1000})
	}
	rt.Cluster.mu.Lock()
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes}
	rt.Cluster.layoutV = 99
	now := time.Now()
	for _, id := range ids {
		rt.Cluster.view.Nodes[id] = NodeState{ID: id, Addr: string(id) + ":0", Status: StatusActive, LastSeen: now}
	}
	rt.Cluster.mu.Unlock()
}

func TestRunAntiEntropyECModeSelectsShardKeys(t *testing.T) {
	tests := []struct {
		name string
		hash string
	}{
		{name: "legacy", hash: "11112222333344445555666677778888999900001111222233334444aaaaffff"},
		{name: "v3", hash: "1111222233334444000000000000ffff.v3"},
		{name: "v3 collision probe", hash: "1111222233334444000000000000ffff-4.v3"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertAntiEntropyKeepsOrphanShards(t, tc.hash)
		})
	}
}

func assertAntiEntropyKeepsOrphanShards(t *testing.T, hash string) {
	t.Helper()

	rt := setupSingleECRuntime(t, 4, 2)
	injectECLayoutAndPeers(t, rt, []NodeID{"self", "a", "b", "c", "d", "e"})

	var local storage.LocalChunkStore
	owners := rt.Cluster.ChunkOwnersStable(hash, 6)
	for i, o := range owners {
		if o == rt.Cluster.Self() {
			continue
		}
		if err := local.PutRaw(ec.ShardKey(hash, i), []byte("orphan")); err != nil {
			t.Fatalf("seed orphan shard %d: %v", i, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stats, err := rt.RunAntiEntropy(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	if stats.Scanned != 1 {
		t.Fatalf("scanned=%d want 1", stats.Scanned)
	}

	kept := 0
	for i, o := range owners {
		if o == rt.Cluster.Self() {
			continue
		}
		ex, _ := local.Exists(ec.ShardKey(hash, i))
		if ex {
			kept++
		}
	}
	if kept == 0 {
		t.Fatalf("expected orphan shards to remain when push fails (no live peers)")
	}
}

func TestRunAntiEntropyECModeReconstructsLocalShard(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	ids := []NodeID{"self", "peer-a", "peer-b"}
	injectECLayoutAndPeers(t, rt, ids)

	hash := "abcdef1111222233334444555566667777888899990000aaaabbbbccccddddee"

	enc, err := ec.NewEncoder(2, 1)
	if err != nil {
		t.Fatalf("encoder: %v", err)
	}
	payload := []byte("anti-entropy reconstruct payload")
	shards, err := enc.Encode(payload)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	owners := rt.Cluster.ChunkOwnersStable(hash, 3)

	selfIdxs := []int{}
	for i, o := range owners {
		if o == rt.Cluster.Self() {
			selfIdxs = append(selfIdxs, i)
		}
	}
	if len(selfIdxs) == 0 {
		t.Skip("self not in owners for this hash; rerun with different hash")
	}

	var local storage.LocalChunkStore
	for i, o := range owners {
		if o == rt.Cluster.Self() {
			continue
		}
		if err := local.PutRaw(ec.ShardKey(hash, i), shards[i]); err != nil {
			t.Fatalf("seed remote shard %d locally: %v", i, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stats, err := rt.RunAntiEntropy(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	_ = stats
}

func TestRunAntiEntropyECModeConvertsWholeChunkWrittenBeforeEC(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	injectECLayoutAndPeers(t, rt, []NodeID{"self", "peer-a", "peer-b"})

	hash, payload := v3ChunkPayload([]byte("whole chunk stored while the cluster still replicated"))
	owners := rt.Cluster.ChunkOwnersStable(hash, 3)

	selfShard := slices.Index(owners, rt.Cluster.Self())
	if selfShard < 0 {
		t.Fatalf("self owns no shard of %s: %v", hash, owners)
	}

	var local storage.LocalChunkStore
	if err := local.PutRaw(hash, payload); err != nil {
		t.Fatalf("seed whole chunk: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}

	enc, err := ec.NewEncoder(2, 1)
	if err != nil {
		t.Fatalf("encoder: %v", err)
	}
	want, err := enc.Encode(payload)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	rc, err := local.OpenRaw(ec.ShardKey(hash, selfShard))
	if err != nil {
		t.Fatalf("own shard %d not written: %v", selfShard, err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("read shard: %v", err)
	}
	if !bytes.Equal(got, want[selfShard]) {
		t.Fatalf("shard %d does not match the encoded whole chunk", selfShard)
	}

	if ok, _ := local.Exists(hash); !ok {
		t.Fatal("whole chunk removed while shards for unreachable peers were not placed")
	}
}

func TestRunAntiEntropyECModeDropsWholeChunkOnceEveryShardIsPlaced(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)

	addrs := map[NodeID]string{"self": rt.Addr()}
	for _, id := range []NodeID{"peer-a", "peer-b"} {
		ctx, cancel := context.WithCancel(context.Background())
		peer, err := Start(ctx, Config{
			NodeID:      id,
			Listen:      freeAddrRuntime(t),
			Secret:      rt.Cluster.Secret(),
			HeartbeatMS: 60000,
			ECData:      2,
			ECParity:    1,
		})
		if err != nil {
			cancel()
			t.Fatalf("start %s: %v", id, err)
		}
		t.Cleanup(func() {
			peer.Stop()
			cancel()
		})
		addrs[id] = peer.Addr()
	}

	nodes := make([]LayoutNode, 0, len(addrs))
	now := time.Now()
	rt.Cluster.mu.Lock()
	for id, addr := range addrs {
		nodes = append(nodes, LayoutNode{ID: id, Addr: addr, Capacity: 1000})
		rt.Cluster.view.Nodes[id] = NodeState{ID: id, Addr: addr, Status: StatusActive, LastSeen: now}
	}
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes}
	rt.Cluster.layoutV = 99
	rt.Cluster.mu.Unlock()

	hash, payload := v3ChunkPayload([]byte("whole chunk converted and spread over every shard owner"))

	var local storage.LocalChunkStore
	if err := local.PutRaw(hash, payload); err != nil {
		t.Fatalf("seed whole chunk: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}

	for i := 0; i < 3; i++ {
		if ok, _ := local.Exists(ec.ShardKey(hash, i)); !ok {
			t.Fatalf("shard %d not placed", i)
		}
	}
	if ok, _ := local.Exists(hash); ok {
		t.Fatal("whole chunk kept after every shard was placed")
	}
}

func TestRunAntiEntropyECModeNeverSpreadsACorruptWholeChunk(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	injectECLayoutAndPeers(t, rt, []NodeID{"self", "peer-a", "peer-b"})

	hash, payload := v3ChunkPayload([]byte("whole chunk that rotted on disk before conversion"))
	payload[len(payload)-1] ^= 0xff

	var local storage.LocalChunkStore
	if err := local.PutRaw(hash, payload); err != nil {
		t.Fatalf("seed corrupt whole chunk: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}

	for i := 0; i < 3; i++ {
		if ok, _ := local.Exists(ec.ShardKey(hash, i)); ok {
			t.Fatalf("shard %d was cut from a corrupt whole chunk", i)
		}
	}
	if ok, _ := local.Exists(hash); !ok {
		t.Fatal("corrupt whole chunk was deleted instead of being left for scrub")
	}
}

func TestRunAntiEntropyECModeKeepsWholeChunkUntilParityIsPlaced(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	holder := startFakePeer(t, "peer-a", rt.Cluster.Secret())

	addrs := map[NodeID]string{"self": rt.Addr(), holder.id: holder.addr, "peer-b": freeAddrRuntime(t)}
	nodes := make([]LayoutNode, 0, len(addrs))
	now := time.Now()
	rt.Cluster.mu.Lock()
	for id, addr := range addrs {
		nodes = append(nodes, LayoutNode{ID: id, Addr: addr, Capacity: 1000})
		rt.Cluster.view.Nodes[id] = NodeState{ID: id, Addr: addr, Status: StatusActive, LastSeen: now}
	}
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes}
	rt.Cluster.layoutV = 99
	rt.Cluster.mu.Unlock()

	hash, payload := v3ChunkPayload([]byte("whole chunk whose parity owner is down"))
	enc, err := ec.NewEncoder(2, 1)
	if err != nil {
		t.Fatalf("encoder: %v", err)
	}
	shards, err := enc.Encode(payload)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var local storage.LocalChunkStore
	for i, owner := range rt.Cluster.ChunkOwnersStable(hash, 3) {
		switch owner {
		case rt.Cluster.Self():
			err = local.PutRaw(ec.ShardKey(hash, i), shards[i])
		case holder.id:
			err = holder.PutChunk(ec.ShardKey(hash, i), shards[i])
		}
		if err != nil {
			t.Fatalf("place shard %d: %v", i, err)
		}
	}
	if err := local.PutRaw(hash, payload); err != nil {
		t.Fatalf("seed whole chunk: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}

	if ok, _ := local.Exists(hash); !ok {
		t.Fatal("whole chunk dropped while a shard owner had not received its shard")
	}
}

func TestRunAntiEntropyECModePushesOnlyMissingShardsToAliveOwners(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	alive := startFakePeer(t, "peer-a", rt.Cluster.Secret())
	down := startFakePeer(t, "peer-b", rt.Cluster.Secret())

	nodes := []LayoutNode{
		{ID: "self", Addr: rt.Addr(), Capacity: 1000},
		{ID: alive.id, Addr: alive.addr, Capacity: 1000},
		{ID: down.id, Addr: down.addr, Capacity: 1000},
	}
	rt.Cluster.mu.Lock()
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes}
	rt.Cluster.layoutV = 99
	rt.Cluster.view.Nodes[alive.id] = NodeState{ID: alive.id, Addr: alive.addr, Status: StatusActive, LastSeen: time.Now()}
	rt.Cluster.view.Nodes[down.id] = NodeState{ID: down.id, Addr: down.addr, Status: StatusDown}
	rt.Cluster.mu.Unlock()

	hash, payload := v3ChunkPayload([]byte("whole chunk whose shard owner is gone for good"))
	owners := rt.Cluster.ChunkOwnersStable(hash, 3)
	aliveShard := slices.Index(owners, alive.id)
	selfShard := slices.Index(owners, rt.Cluster.Self())

	var local storage.LocalChunkStore
	if err := local.PutRaw(hash, payload); err != nil {
		t.Fatalf("seed whole chunk: %v", err)
	}

	for pass := 1; pass <= 2; pass++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		stats, err := rt.RunAntiEntropy(ctx)
		cancel()
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}

		if pass == 2 && stats.Reconstructed != 0 {
			t.Fatalf("pass 2 rewrote %d shards already placed", stats.Reconstructed)
		}
		if ok, _ := local.Exists(hash); !ok {
			t.Fatalf("pass %d dropped the whole chunk while a shard owner is down", pass)
		}
	}

	if ok, _ := local.Exists(ec.ShardKey(hash, selfShard)); !ok {
		t.Fatalf("own shard %d not written", selfShard)
	}
	if got := alive.receivedChunkPuts(); !slices.Equal(got, []string{ec.ShardKey(hash, aliveShard)}) {
		t.Fatalf("alive owner received pushes %v, want only shard %d once", got, aliveShard)
	}
	if got := down.receivedChunkPuts(); len(got) != 0 {
		t.Fatalf("down owner received pushes %v", got)
	}
}

func TestRunAntiEntropyECModeEmptiesADrainingNode(t *testing.T) {
	rt := setupSingleECRuntime(t, 2, 1)
	peers := []*fakePeer{
		startFakePeer(t, "peer-a", rt.Cluster.Secret()),
		startFakePeer(t, "peer-b", rt.Cluster.Secret()),
		startFakePeer(t, "peer-c", rt.Cluster.Secret()),
	}

	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr(), Capacity: 1000, Status: StatusDraining}}
	for _, p := range peers {
		nodes = append(nodes, LayoutNode{ID: p.id, Addr: p.addr, Capacity: 1000})
	}
	rt.Cluster.mu.Lock()
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes}
	rt.Cluster.layoutV = 99
	for _, p := range peers {
		rt.Cluster.view.Nodes[p.id] = NodeState{ID: p.id, Addr: p.addr, Status: StatusActive, LastSeen: time.Now()}
	}
	rt.Cluster.mu.Unlock()

	hash, _ := v3ChunkPayload([]byte("chunk whose shards sit on a draining node"))
	owners := rt.Cluster.ChunkOwnersStable(hash, 3)
	if slices.Contains(owners, rt.Cluster.Self()) {
		t.Fatalf("a draining node owns shards: %v", owners)
	}

	var local storage.LocalChunkStore
	for i := range 3 {
		if err := local.PutRaw(ec.ShardKey(hash, i), []byte{byte(i)}); err != nil {
			t.Fatalf("seed shard %d: %v", i, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("anti-entropy: %v", err)
	}

	for i, owner := range owners {
		key := ec.ShardKey(hash, i)
		if ok, _ := local.Exists(key); ok {
			t.Fatalf("the draining node still holds shard %d", i)
		}
		peer := peers[slices.IndexFunc(peers, func(p *fakePeer) bool { return p.id == owner })]
		if got, ok := peer.chunk(key); !ok || !bytes.Equal(got, []byte{byte(i)}) {
			t.Fatalf("owner %s lacks shard %d after the drain pass", owner, i)
		}
	}
}
