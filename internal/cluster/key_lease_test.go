package cluster

import (
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

func heldLeaseID(t *testing.T, store *ClusteredMetadataStore, key string) string {
	t.Helper()
	id, err := store.replica.leases.heldLeaseFor("b", key)
	if err != nil || id == "" {
		t.Fatalf("held lease on %s = %q, %v", key, id, err)
	}
	return id
}

func TestKeyLeaseSerialisesHolders(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")

	unlock, err := tc.store.LockKey("b", "k")
	if err != nil {
		t.Fatalf("lock: %v", err)
	}

	second := make(chan error, 1)
	go func() {
		other := NewClusteredMetadataStore(&Runtime{Cluster: tc.store.cl, Pool: tc.store.pool, metadata: newMetadataReplica(time.Now)})
		unlockOther, err := other.LockKey("b", "k")
		if err == nil {
			unlockOther()
		}
		second <- err
	}()

	select {
	case err := <-second:
		t.Fatalf("a second holder got the lease while the first held it (err %v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	unlock()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("second holder after release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second holder never got the released lease")
	}
}

func TestWriteUnderALostLeaseIsRefused(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	unlock, err := tc.store.LockKey("b", "k")
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer unlock()

	if err := tc.store.PutRaw("b", "k", []byte("v1")); err != nil {
		t.Fatalf("put under the lease: %v", err)
	}

	id := heldLeaseID(t, tc.store, "k")
	for _, peer := range tc.peers {
		peer.leases.release(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: id})
	}
	err = tc.store.PutRaw("b", "k", []byte("stale"))
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("put after the owners dropped the lease: err=%v, want ErrDrivesUnavailable", err)
	}
	for id, peer := range tc.peers {
		if got := peer.value("k"); got == "stale" {
			t.Fatalf("owner %s applied a write whose lease it no longer grants", id)
		}
	}
}

func TestWriteOutsideAnyLeaseStillApplies(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	if err := tc.store.PutRaw("b", "k", []byte("v1")); err != nil {
		t.Fatalf("put without a lease: %v", err)
	}
}

func TestOwnerGrantsNothingUntilThePreviousRunsLeasesExpired(t *testing.T) {
	clock := newManualClock()
	leases := newKeyLeases(clock.Now)
	leases.grantsFrom = clock.Now().Add(keyLeaseTTL)

	request := &rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l1"}
	if grant, err := leases.grant(request); err != nil || grant.Granted {
		t.Fatalf("grant right after a restart = %v, %v; want refused", grant, err)
	}
	clock.advance(keyLeaseTTL + time.Millisecond)
	if grant, err := leases.grant(request); err != nil || !grant.Granted {
		t.Fatalf("grant once the previous leases expired = %v, %v; want granted", grant, err)
	}
}

func TestOwnerRefusesALeaseRequestedUnderAnOlderLayout(t *testing.T) {
	leases := newKeyLeases(time.Now)
	leases.layout = func() uint64 { return 3 }

	if grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l1", LayoutVersion: 2}); grant.Granted {
		t.Fatal("an owner on layout 3 granted a lease asked under layout 2")
	}
	if grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l1", LayoutVersion: 3}); !grant.Granted {
		t.Fatal("an owner refused a lease asked under its own layout")
	}
}

func TestExpiredLeaseCanBeTakenAndHandsOverItsLastWriter(t *testing.T) {
	clock := newManualClock()
	leases := newKeyLeases(clock.Now)
	writer := &rpc.ReplicationCursor{NodeId: "a", Epoch: 7, Seq: 42}

	if grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l1"}); !grant.Granted {
		t.Fatal("first lease refused")
	}
	if grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l2"}); grant.Granted {
		t.Fatal("a live lease was granted twice")
	}
	leases.release(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l1", LastWriter: writer})

	grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l2"})
	if !grant.Granted || grant.LastWriter.GetSeq() != 42 {
		t.Fatalf("grant after release = %v, want granted with the last writer", grant)
	}

	clock.advance(keyLeaseTTL + time.Millisecond)
	if leases.live("b", "k", "l2") {
		t.Fatal("a lease outlived its length")
	}
	if grant, _ := leases.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l3"}); !grant.Granted {
		t.Fatal("an expired lease blocked the next holder")
	}
}

func TestLeaseNeedsAMajorityInEveryLayoutNotHandedOff(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c", "d", "e")
	previous := &Layout{Version: 1, Nodes: []LayoutNode{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	if err := persistLayoutVersion(previous); err != nil {
		t.Fatalf("store layout 1: %v", err)
	}
	c := tc.store.cl
	c.mu.Lock()
	c.layout = &Layout{Version: 2, Nodes: []LayoutNode{{ID: "c", Addr: tc.peers["c"].addr}, {ID: "d", Addr: tc.peers["d"].addr}, {ID: "e", Addr: tc.peers["e"].addr}}}
	c.layoutV = 2
	c.mu.Unlock()
	for _, id := range []NodeID{"a", "b", "c", "d", "e"} {
		tc.setSynced(id, 2)
	}
	tc.setSynced("self", 2)

	if sets := tc.store.lockOwnerSets("b", "k"); len(sets) != 1 {
		t.Fatalf("owner sets once settled = %v, want the current layout only", sets)
	}

	tc.setSynced("d", 1)
	sets := tc.store.lockOwnerSets("b", "k")
	if len(sets) != 2 {
		t.Fatalf("owner sets during a handoff = %v, want both layouts", sets)
	}

	tc.setStatus("a", StatusDown)
	tc.setStatus("b", StatusDown)
	if _, err := tc.store.acquireKeyLease("b", "k", "l1"); !errors.Is(err, errKeyLeaseContended) {
		t.Fatalf("lease without a majority of the previous owners: err=%v, want contended", err)
	}
}

func TestCleanShutdownLetsTheNextStartGrantOnceItsLeasesEnd(t *testing.T) {
	setupWALDB(t)
	clock := newManualClock()
	db := database.LocalStore()

	first := newKeyLeases(clock.Now)
	if err := first.load(db); err != nil {
		t.Fatalf("load: %v", err)
	}
	if grant, _ := first.grant(&rpc.KeyLease{Bucket: "b", Key: "released", Lease: "l1"}); !grant.Granted {
		t.Fatal("first lease refused")
	}
	first.release(&rpc.KeyLease{Bucket: "b", Key: "released", Lease: "l1"})
	if err := first.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if grant, _ := first.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "late"}); grant.Granted {
		t.Fatal("a closed owner granted a lease")
	}

	restarted := newKeyLeases(clock.Now)
	if err := restarted.load(db); err != nil {
		t.Fatalf("load after a clean shutdown: %v", err)
	}
	if grant, _ := restarted.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l2"}); !grant.Granted {
		t.Fatal("a clean restart with no live lease still waited before granting")
	}

	clock.advance(time.Second)
	if err := restarted.close(); err != nil {
		t.Fatalf("close with a live lease: %v", err)
	}
	again := newKeyLeases(clock.Now)
	if err := again.load(db); err != nil {
		t.Fatalf("load: %v", err)
	}
	if grant, _ := again.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l3"}); grant.Granted {
		t.Fatal("a restart granted while a lease from before the shutdown was still live")
	}
	clock.advance(keyLeaseTTL)
	if grant, _ := again.grant(&rpc.KeyLease{Bucket: "b", Key: "k", Lease: "l3"}); !grant.Granted {
		t.Fatal("a restart kept refusing after the leases from before the shutdown ended")
	}
}
