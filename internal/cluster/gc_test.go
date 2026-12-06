package cluster

import (
	"os"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	gcLiveChunk  = "aaaa000000000000000000000000000000000000000000000000000000000001"
	gcHeldChunk  = "bbbb000000000000000000000000000000000000000000000000000000000002"
	gcOrphan     = "cccc000000000000000000000000000000000000000000000000000000000003"
	gcYoung      = "dddd000000000000000000000000000000000000000000000000000000000004"
	gcLiveShards = "eeee000000000000000000000000000000000000000000000000000000000005"
)

func storeAgedChunk(t *testing.T, key string, age time.Duration) string {
	t.Helper()
	if err := (storage.LocalChunkStore{}).PutRaw(key, []byte(key)); err != nil {
		t.Fatalf("store %s: %v", key, err)
	}
	path := config.ChunkHashToPath(key)
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("age %s: %v", key, err)
	}
	return path
}

func TestLiveChunkSetSurvivesTheWire(t *testing.T) {
	set := storage.NewLiveChunkSet()
	set.Add(gcLiveChunk)
	encoded, err := set.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	decoded, err := storage.UnmarshalLiveChunkSet(encoded)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !decoded.MayContain(gcLiveChunk) || decoded.MayContain(gcOrphan) {
		t.Fatal("the decoded live set does not answer like the original")
	}
	if _, err := storage.UnmarshalLiveChunkSet(encoded[:len(encoded)-3]); err == nil {
		t.Fatal("a truncated live set decoded")
	}
}

func TestNodeSweepKeepsLiveHeldAndYoungChunks(t *testing.T) {
	rt := setupSingleECRuntime(t, 0, 0)

	paths := map[string]string{
		gcLiveChunk: storeAgedChunk(t, gcLiveChunk, 2*time.Hour),
		gcHeldChunk: storeAgedChunk(t, gcHeldChunk, 2*time.Hour),
		gcOrphan:    storeAgedChunk(t, gcOrphan, 2*time.Hour),
		gcYoung:     storeAgedChunk(t, gcYoung, time.Minute),
	}
	shard := gcLiveShards + "_s1"
	paths[shard] = storeAgedChunk(t, shard, 2*time.Hour)

	session := &rpc.GCSession{Id: "gc1", DeadlineMs: time.Now().Add(time.Minute).UnixMilli()}
	if _, err := rt.gc.Begin(session); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := rt.gc.Begin(&rpc.GCSession{Id: "gc2"}); err == nil {
		t.Fatal("a second collection opened while one runs")
	}

	live := storage.NewLiveChunkSet()
	live.Add(gcLiveChunk)
	live.Add(gcLiveShards)
	encoded, err := live.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	reply, err := rt.gc.Sweep("gc1", encoded, []string{gcHeldChunk}, false)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if reply.Deleted != 1 {
		t.Fatalf("deleted %d chunks, want only the orphan", reply.Deleted)
	}
	for key, path := range paths {
		_, statErr := os.Stat(path)
		if gone := os.IsNotExist(statErr); gone != (key == gcOrphan) {
			t.Fatalf("%s: removed=%v after the sweep", key, gone)
		}
	}

	if _, err := rt.gc.Begin(&rpc.GCSession{Id: "gc3", DeadlineMs: time.Now().Add(time.Minute).UnixMilli()}); err != nil {
		t.Fatalf("the sweep did not close its window: %v", err)
	}
	rt.gc.End(&rpc.GCSession{Id: "gc3"})
}

func TestNodeSweepKeepsAChunkReusedDuringTheWindow(t *testing.T) {
	rt := setupSingleECRuntime(t, 0, 0)
	path := storeAgedChunk(t, gcOrphan, 2*time.Hour)

	if _, err := rt.gc.Begin(&rpc.GCSession{Id: "gc1", DeadlineMs: time.Now().Add(time.Minute).UnixMilli()}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if ok, err := (storage.LocalChunkStore{}).Touch(gcOrphan); err != nil || !ok {
		t.Fatalf("touch: %v, %v", ok, err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("age again: %v", err)
	}

	encoded, err := storage.NewLiveChunkSet().MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := rt.gc.Sweep("gc1", encoded, nil, false); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a chunk a writer reused during the window was removed: %v", err)
	}
}

func TestClusterCollectionNeedsEveryMemberUp(t *testing.T) {
	rt := setupSingleECRuntime(t, 0, 0)
	injectECLayoutAndPeers(t, rt, []NodeID{"self", "peer"})
	rt.Cluster.mu.Lock()
	rt.Cluster.view.Nodes["peer"] = NodeState{ID: "peer", Status: StatusDown}
	rt.Cluster.mu.Unlock()

	if _, err := rt.CollectGarbage(t.Context(), false); err == nil {
		t.Fatal("a collection ran with a member down")
	}
}
