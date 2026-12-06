package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

type purgeTestCluster struct {
	runtime *Runtime
	log     *replicationLog
	clock   *manualClock
	peers   map[NodeID]*fakePeer
}

func startPurgeTestCluster(t *testing.T) *purgeTestCluster {
	t.Helper()
	clock := newManualClock()
	pc := &purgeTestCluster{clock: clock, peers: map[NodeID]*fakePeer{}}

	c := New(Config{NodeID: "self", Listen: "127.0.0.1:1", Secret: quorumTestSecret, HeartbeatMS: 60000, NowFn: clock.Now})
	layout := []LayoutNode{{ID: "self", Addr: "127.0.0.1:1"}}
	c.mu.Lock()
	for _, id := range []NodeID{"a", "b"} {
		peer := startFakePeer(t, id, quorumTestSecret)
		pc.peers[id] = peer
		c.view.Nodes[id] = NodeState{ID: id, Addr: peer.addr, Status: StatusActive, LastSeen: time.Now()}
		layout = append(layout, LayoutNode{ID: id, Addr: peer.addr})
	}
	c.layout = &Layout{Version: 1, Nodes: layout}
	c.layoutV = 1
	c.mu.Unlock()

	pool := NewConnPool("self", quorumTestSecret, c.NodeAddr)
	t.Cleanup(pool.Close)

	pc.log = openTestLog(t, "self", clock)
	pc.log.retention = time.Hour
	pc.runtime = &Runtime{Cluster: c, Pool: pool, replication: pc.log}
	return pc
}

func (pc *purgeTestCluster) purge(t *testing.T) int {
	t.Helper()
	dropped, err := pc.runtime.purgeRecordTombstones(context.Background())
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	return dropped
}

func TestRecordTombstonePurge(t *testing.T) {
	const key = "mpu:bucket/key/upload"

	tests := []struct {
		name    string
		age     time.Duration
		prepare func(pc *purgeTestCluster, tombstone *rpc.RecordState)
		dropped int
	}{
		{name: "no member holds the record", age: 2 * time.Hour, prepare: func(*purgeTestCluster, *rpc.RecordState) {}, dropped: 1},
		{name: "every member holds the tombstone", age: 2 * time.Hour, prepare: func(pc *purgeTestCluster, tombstone *rpc.RecordState) {
			pc.peers["a"].hold(key, &rpc.HeldRecord{State: tombstone})
			pc.peers["b"].hold(key, &rpc.HeldRecord{State: tombstone})
		}, dropped: 1},
		{name: "a member holds the record", age: 2 * time.Hour, prepare: func(pc *purgeTestCluster, tombstone *rpc.RecordState) {
			pc.peers["a"].hold(key, &rpc.HeldRecord{State: &rpc.RecordState{Clock: tombstone.Clock - 1, Origin: "a"}, Present: true})
		}, dropped: 0},
		{name: "a member holds the record without a state", age: 2 * time.Hour, prepare: func(pc *purgeTestCluster, _ *rpc.RecordState) {
			pc.peers["b"].hold(key, &rpc.HeldRecord{Present: true})
		}, dropped: 0},
		{name: "a member is down", age: 2 * time.Hour, prepare: func(pc *purgeTestCluster, _ *rpc.RecordState) {
			pc.runtime.Cluster.mu.Lock()
			state := pc.runtime.Cluster.view.Nodes["b"]
			state.Status = StatusDown
			pc.runtime.Cluster.view.Nodes["b"] = state
			pc.runtime.Cluster.mu.Unlock()
		}, dropped: 0},
		{name: "the tombstone is within the retention", age: 30 * time.Minute, prepare: func(*purgeTestCluster, *rpc.RecordState) {}, dropped: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pc := startPurgeTestCluster(t)
			mustPut(t, pc.log, key, "open")
			pc.clock.advance(time.Second)
			mustDelete(t, pc.log, key)

			tombstone, err := readRecordState(pc.log.db, []byte(key))
			if err != nil || tombstone == nil || !tombstone.Tombstone {
				t.Fatalf("tombstone = %v, %v", tombstone, err)
			}
			tt.prepare(pc, tombstone)
			pc.clock.advance(tt.age)

			if dropped := pc.purge(t); dropped != tt.dropped {
				t.Fatalf("dropped %d tombstones, want %d", dropped, tt.dropped)
			}
		})
	}
}

func TestRecordTombstonePurgeKeepsSettingTombstones(t *testing.T) {
	pc := startPurgeTestCluster(t)
	mustPut(t, pc.log, "s3key:k", "v")
	pc.clock.advance(time.Second)
	mustDelete(t, pc.log, "s3key:k")
	pc.clock.advance(24 * time.Hour)

	if dropped := pc.purge(t); dropped != 0 {
		t.Fatalf("dropped %d setting tombstones", dropped)
	}
}
