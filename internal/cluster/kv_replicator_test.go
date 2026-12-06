package cluster

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

func TestIsReplicatedKeyrings(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{name: "sse-s3 keyring", key: "ssekr:keys:default", want: true},
		{name: "kms key", key: "ssekms:keys:hangar-default", want: true},
		{name: "object metadata", key: "meta:b/obj", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isReplicated([]byte(tt.key)); got != tt.want {
				t.Fatalf("isReplicated(%q)=%v want %v", tt.key, got, tt.want)
			}
		})
	}
}

func TestKVReplicatorDeliversOpsOfOneKeyInOrder(t *testing.T) {
	secret := testSecret(0x21)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer-a", secret)
	markPeersActive(rt, peer)

	replicator := newKVReplicator(rt.Cluster, rt.Pool)
	key := []byte("bucket:ordered")

	for round := 0; round < 50; round++ {
		replicator.OnPut(key, []byte(fmt.Sprintf("first-%d", round)))
		replicator.OnDelete(key)
		replicator.OnPut(key, []byte(fmt.Sprintf("last-%d", round)))
	}

	ops := waitForKVOps(t, peer, 150)
	for i, op := range ops {
		round := i / 3
		var want string
		switch i % 3 {
		case 0:
			want = "put first-" + fmt.Sprint(round)
		case 1:
			want = "del "
		case 2:
			want = "put last-" + fmt.Sprint(round)
		}
		if got := op.Op + " " + string(op.Value); got != want {
			t.Fatalf("op %d = %q want %q", i, got, want)
		}
	}
}

func TestKVReplicatorBoundsGoroutinesOnALargeDeleteBatch(t *testing.T) {
	secret := testSecret(0x22)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer-a", secret)
	markPeersActive(rt, peer)

	const keyCount = 20000
	keys := make([][]byte, keyCount)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("version:bucket/key/%06d", i))
	}

	before := runtime.NumGoroutine()
	if err := database.LocalStore().DeleteBatch(keys); err != nil {
		t.Fatalf("delete batch: %v", err)
	}
	if after := runtime.NumGoroutine(); after > before+10 {
		t.Fatalf("delete batch of %d keys left %d goroutines running, %d before", keyCount, after, before)
	}

	ops := waitForKVOps(t, peer, keyCount)
	for i, op := range ops {
		if op.Op != "del" || string(op.Key) != string(keys[i]) {
			t.Fatalf("op %d = %s %q want del %q", i, op.Op, op.Key, keys[i])
		}
	}
}

func TestKVReplicatorNeverBlocksOnAStalledPeer(t *testing.T) {
	secret := testSecret(0x23)
	rt := startTestRuntime(t, "self", secret)
	peer := startFakePeer(t, "peer-a", secret)
	gate := make(chan struct{})
	peer.mu.Lock()
	peer.kvGate = gate
	peer.mu.Unlock()
	t.Cleanup(func() { close(gate) })
	markPeersActive(rt, peer)

	replicator := newKVReplicator(rt.Cluster, rt.Pool)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < kvReplicationQueueSize+1000; i++ {
			replicator.OnPut([]byte("bucket:stalled"), []byte("value"))
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("writes blocked behind a stalled peer")
	}
}

func waitForKVOps(t *testing.T, peer *fakePeer, count int) []*rpc.KVOp {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ops := peer.receivedKVOps()
		if len(ops) >= count {
			return ops
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("peer received %d replicated ops, want %d", len(peer.receivedKVOps()), count)
	return nil
}
