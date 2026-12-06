package cluster

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

func layoutPointer(version uint64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], version)
	return buf[:]
}

func assertLayoutVersion(t *testing.T, rt *Runtime, want uint64) {
	t.Helper()
	if got := rt.Cluster.LayoutVersion(); got != want {
		t.Fatalf("in-memory layout v%d want v%d", got, want)
	}
	stored, err := CurrentLayoutVersion()
	if err != nil {
		t.Fatalf("stored layout version: %v", err)
	}
	if stored != want {
		t.Fatalf("stored layout pointer v%d want v%d", stored, want)
	}
}

func TestAdoptLayoutNeverRollsBack(t *testing.T) {
	secret := testSecret(0x21)
	rt := startTestRuntime(t, "self", secret)
	self := LayoutNode{ID: "self", Addr: rt.Addr()}

	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 3, self)); err != nil {
		t.Fatalf("adopt v3: %v", err)
	}
	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 2, self)); err != nil {
		t.Fatalf("adopt v2: %v", err)
	}

	assertLayoutVersion(t, rt, 3)
}

func TestReplicatedLayoutPointer(t *testing.T) {
	secret := testSecret(0x22)

	tests := []struct {
		name        string
		pointer     uint64
		bodyOnPeer  bool
		bodyLocally bool
		want        uint64
	}{
		{name: "pointer before its body fetches the body", pointer: 5, bodyOnPeer: true, want: 5},
		{name: "pointer after its body adopts it", pointer: 5, bodyLocally: true, want: 5},
		{name: "late pointer to an older layout is ignored", pointer: 2, bodyLocally: true, want: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := startTestRuntime(t, "self", secret)
			peer := startFakePeer(t, "peer", secret)
			nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: peer.id, Addr: peer.addr}}

			if err := rt.Cluster.AdoptLayout(signedLayout(secret, 3, nodes...)); err != nil {
				t.Fatalf("adopt v3: %v", err)
			}
			markPeersActive(rt, peer)

			target := signedLayout(secret, tt.pointer, nodes...)
			if tt.bodyOnPeer {
				peer.holdLayout(target, true)
			}
			if tt.bodyLocally {
				data, err := json.Marshal(target)
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				if err := (localKVHandler{}).ReplicateKV(&rpc.KVOp{Op: "put", Key: layoutKey(tt.pointer), Value: data}); err != nil {
					t.Fatalf("replicate body: %v", err)
				}
			}

			if err := (localKVHandler{}).ReplicateKV(&rpc.KVOp{Op: "put", Key: []byte(layoutCurrentKey), Value: layoutPointer(tt.pointer)}); err != nil {
				t.Fatalf("replicate pointer: %v", err)
			}

			waitFor(t, 5*time.Second, "replicated layout pointer adopted", func() bool {
				return rt.Cluster.LayoutVersion() == tt.want
			})
			assertLayoutVersion(t, rt, tt.want)
		})
	}
}

func TestReplicatedLayoutPointerAcknowledgesBeforeTheBodyArrives(t *testing.T) {
	secret := testSecret(0x25)
	rt := startTestRuntime(t, "self", secret)

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = silent.Close() })

	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: "silent", Addr: silent.Addr().String()}}
	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 3, nodes...)); err != nil {
		t.Fatalf("adopt v3: %v", err)
	}
	now := time.Now()
	rt.Cluster.mu.Lock()
	rt.Cluster.view.Upsert(NodeState{ID: "silent", Addr: silent.Addr().String(), Status: StatusActive, LastSeen: now})
	rt.Cluster.mu.Unlock()

	started := time.Now()
	if err := (localKVHandler{}).ReplicateKV(&rpc.KVOp{Op: "put", Key: []byte(layoutCurrentKey), Value: layoutPointer(4)}); err != nil {
		t.Fatalf("replicate pointer: %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("pointer acknowledged after %v, while its body was still being fetched", elapsed)
	}
}

func TestCatchUpLayoutReplacesAnInvalidLocalRecordFromAPeer(t *testing.T) {
	secret := testSecret(0x26)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer", secret)
	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: peer.id, Addr: peer.addr}}

	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 1, nodes...)); err != nil {
		t.Fatalf("adopt v1: %v", err)
	}
	peer.holdLayout(signedLayout(secret, 2, nodes...), true)

	forged, err := json.Marshal(signedLayout(testSecret(0x99), 2, nodes...))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := database.LocalStore().PutSilent(layoutKey(2), forged); err != nil {
		t.Fatalf("store invalid record: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.catchUpLayout(ctx, 2, []NodeID{peer.id}); err != nil {
		t.Fatalf("catch up: %v", err)
	}
	assertLayoutVersion(t, rt, 2)
}

func TestHeartbeatAheadPullsLayoutFromPeer(t *testing.T) {
	secret := testSecret(0x23)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer", secret)
	nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: peer.id, Addr: peer.addr}}

	if err := rt.Cluster.AdoptLayout(signedLayout(secret, 1, nodes...)); err != nil {
		t.Fatalf("adopt v1: %v", err)
	}
	peer.holdLayout(signedLayout(secret, 4, nodes...), true)

	rt.Cluster.OnHeartbeat(&rpc.Heartbeat{NodeId: string(peer.id), LayoutVersion: 4})

	waitFor(t, 5*time.Second, "layout v4 pulled after heartbeat", func() bool {
		return rt.Cluster.LayoutVersion() == 4
	})
	assertLayoutVersion(t, rt, 4)
}

func TestBulkSyncAdoptsOnlyANewerLayout(t *testing.T) {
	secret := testSecret(0x24)

	tests := []struct {
		name        string
		peerCurrent uint64
		want        uint64
	}{
		{name: "peer ahead", peerCurrent: 6, want: 6},
		{name: "peer behind", peerCurrent: 2, want: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := startTestRuntime(t, "self", secret)
			peer := startFakePeer(t, "peer", secret)
			nodes := []LayoutNode{{ID: "self", Addr: rt.Addr()}, {ID: peer.id, Addr: peer.addr}}

			if err := rt.Cluster.AdoptLayout(signedLayout(secret, 3, nodes...)); err != nil {
				t.Fatalf("adopt v3: %v", err)
			}
			peer.holdLayout(signedLayout(secret, tt.peerCurrent, nodes...), true)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := rt.PullBulkSyncFrom(ctx, peer.id); err != nil {
				t.Fatalf("bulk sync: %v", err)
			}

			assertLayoutVersion(t, rt, tt.want)
			if _, err := database.LocalStore().Get(layoutKey(tt.peerCurrent)); err != nil {
				t.Fatalf("layout body v%d not synced: %v", tt.peerCurrent, err)
			}
		})
	}
}
