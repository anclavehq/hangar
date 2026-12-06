package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/storage"
	dbutils "github.com/anclavehq/hangar/pkg/database"
)

func TestLayoutWithoutGeometrySignsAsBefore(t *testing.T) {
	l := &Layout{Version: 3, Nodes: []LayoutNode{{ID: "a", Addr: "a:1"}}}
	before, err := json.Marshal(struct {
		Version uint64       `json:"v"`
		Nodes   []LayoutNode `json:"n"`
	}{Version: l.Version, Nodes: l.Nodes})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(l.signingBytes(), before) {
		t.Fatalf("a layout without geometry signs %s, releases before 0.18 signed %s", l.signingBytes(), before)
	}

	l.ECGeometries = []ECGeometry{{Data: 2, Parity: 1}}
	if bytes.Equal(l.signingBytes(), before) {
		t.Fatal("the signature does not cover the geometry")
	}
}

func TestShardKeysNameTheirGeometry(t *testing.T) {
	c := ecTestCluster(t, 2, 2, []NodeID{"self", "a", "b", "c"})
	c.layout.ECGeometries = []ECGeometry{{}, {Data: 2, Parity: 1}, {Data: 2, Parity: 2}}

	plain := c.shardKey(ECGeometry{Data: 2, Parity: 1}, "chunk", 1)
	named := c.shardKey(ECGeometry{Data: 2, Parity: 2}, "chunk", 3)
	if plain != "chunk_s1" || named != "chunk_e2-2_s3" {
		t.Fatalf("shard keys %q and %q", plain, named)
	}
	for _, key := range []string{plain, named} {
		if got := dbutils.ChunkIDOfKey(key); got != "chunk" {
			t.Fatalf("%q belongs to %q", key, got)
		}
	}
	if past := c.pastGeometries(); !slices.Equal(past, []ECGeometry{{Data: 2, Parity: 1}}) {
		t.Fatalf("past geometries %v", past)
	}
}

func geometryTestRuntime(t *testing.T, configured ECGeometry, recorded []ECGeometry, peers ...NodeID) *Runtime {
	t.Helper()
	rt := setupSingleECRuntime(t, configured.Data, configured.Parity)
	injectECLayoutAndPeers(t, rt, append([]NodeID{"self"}, peers...))

	rt.Cluster.mu.Lock()
	rt.Cluster.layout.ECGeometries = recorded
	for _, id := range peers {
		state := rt.Cluster.view.Nodes[id]
		state.MetadataSynced = rt.Cluster.layoutV
		state.Geometry = configured
		rt.Cluster.view.Nodes[id] = state
	}
	rt.Cluster.mu.Unlock()
	rt.Cluster.metadataSynced.Store(rt.Cluster.LayoutVersion())
	return rt
}

func TestClusterSwitchesGeometryOnceEveryMemberIsConfiguredWithIt(t *testing.T) {
	from, to := ECGeometry{Data: 2, Parity: 1}, ECGeometry{Data: 2, Parity: 2}
	rt := geometryTestRuntime(t, to, []ECGeometry{from}, "x", "y", "z")

	rt.Cluster.mu.Lock()
	lagging := rt.Cluster.view.Nodes["y"]
	lagging.Geometry = from
	rt.Cluster.view.Nodes["y"] = lagging
	rt.Cluster.mu.Unlock()

	if switched, err := rt.Cluster.followConfiguredGeometry(); switched || err != nil {
		t.Fatalf("switched=%v err=%v while a member is configured with %s", switched, err, from)
	}

	rt.Cluster.mu.Lock()
	lagging.Geometry = to
	lagging.Status = StatusDown
	rt.Cluster.view.Nodes["y"] = lagging
	rt.Cluster.mu.Unlock()
	if switched, err := rt.Cluster.followConfiguredGeometry(); switched || err != nil {
		t.Fatalf("switched=%v err=%v while a member is down", switched, err)
	}

	rt.Cluster.mu.Lock()
	lagging.Status = StatusActive
	rt.Cluster.view.Nodes["y"] = lagging
	rt.Cluster.mu.Unlock()
	switched, err := rt.Cluster.followConfiguredGeometry()
	if !switched || err != nil {
		t.Fatalf("switched=%v err=%v once every member is configured with %s", switched, err, to)
	}
	if got := rt.Cluster.Layout().ECGeometries; !slices.Equal(got, []ECGeometry{from, to}) {
		t.Fatalf("layout geometries %v", got)
	}
	if rt.Cluster.Geometry() != to {
		t.Fatalf("cluster geometry %s", rt.Cluster.Geometry())
	}
}

func TestClusterRefusesAGeometryWiderThanItsNodes(t *testing.T) {
	rt := geometryTestRuntime(t, ECGeometry{Data: 4, Parity: 2}, []ECGeometry{{Data: 2, Parity: 1}}, "x", "y", "z")
	if switched, err := rt.Cluster.followConfiguredGeometry(); switched || err == nil {
		t.Fatalf("switched=%v err=%v for 4+2 on four nodes", switched, err)
	}
}

func TestChunksOfAnEarlierGeometryStayReadableAndMoveToTheNewOne(t *testing.T) {
	from, to := ECGeometry{Data: 2, Parity: 1}, ECGeometry{Data: 2, Parity: 2}
	rt := setupSingleECRuntime(t, to.Data, to.Parity)
	peers := []*fakePeer{
		startFakePeer(t, "peer-a", rt.Cluster.Secret()),
		startFakePeer(t, "peer-b", rt.Cluster.Secret()),
		startFakePeer(t, "peer-c", rt.Cluster.Secret()),
	}
	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr(), Capacity: 1000}}
	for _, p := range peers {
		nodes = append(nodes, LayoutNode{ID: p.id, Addr: p.addr, Capacity: 1000})
	}
	rt.Cluster.mu.Lock()
	rt.Cluster.layout = &Layout{Version: 99, Nodes: nodes, ECGeometries: []ECGeometry{from, to}}
	rt.Cluster.layoutV = 99
	for _, p := range peers {
		rt.Cluster.view.Nodes[p.id] = NodeState{ID: p.id, Addr: p.addr, Status: StatusActive, LastSeen: time.Now()}
	}
	rt.Cluster.mu.Unlock()
	holder := func(id NodeID) *fakePeer {
		return peers[slices.IndexFunc(peers, func(p *fakePeer) bool { return p.id == id })]
	}

	var hash string
	var stored []byte
	for i := 0; ; i++ {
		hash, stored = v3ChunkPayload([]byte("chunk written before the geometry change " + string(rune('a'+i))))
		if slices.Contains(rt.Cluster.ChunkOwnersStable(hash, from.Total()), rt.Cluster.Self()) {
			break
		}
	}

	var local storage.LocalChunkStore
	enc, err := encoderFor(from)
	if err != nil {
		t.Fatal(err)
	}
	shards, err := enc.Encode(stored)
	if err != nil {
		t.Fatal(err)
	}
	var selfKey string
	for i, owner := range rt.Cluster.ChunkOwnersStable(hash, from.Total()) {
		key := rt.Cluster.shardKey(from, hash, i)
		if owner == rt.Cluster.Self() {
			selfKey = key
			err = local.PutRaw(key, shards[i])
		} else {
			err = holder(owner).PutChunk(key, shards[i])
		}
		if err != nil {
			t.Fatalf("seed shard %d: %v", i, err)
		}
	}

	store := NewClusteredChunkStore(rt.Cluster, rt.Pool)
	readBack := func(stage string) {
		t.Helper()
		rc, err := store.OpenRaw(hash)
		if err != nil {
			t.Fatalf("%s: read: %v", stage, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || !bytes.Equal(got, stored) {
			t.Fatalf("%s: read %d bytes, err %v", stage, len(got), err)
		}
	}
	readBack("before anti-entropy")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := rt.RunAntiEntropy(ctx); err != nil {
		t.Fatalf("anti-entropy: %v", err)
	}

	if ok, _ := local.Exists(selfKey); ok {
		t.Fatalf("this node kept its %s shard %s", from, selfKey)
	}
	for i, owner := range rt.Cluster.ChunkOwnersStable(hash, to.Total()) {
		key := rt.Cluster.shardKey(to, hash, i)
		var present bool
		if owner == rt.Cluster.Self() {
			present, _ = local.Exists(key)
		} else {
			_, present = holder(owner).chunk(key)
		}
		if !present {
			t.Fatalf("owner %s lacks %s shard %d", owner, to, i)
		}
	}
	readBack("after anti-entropy")
}
