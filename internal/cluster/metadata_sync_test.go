package cluster

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

func applyLocal(t *testing.T, tc *metadataTestCluster, key, value string, clock uint64) {
	t.Helper()
	record := &rpc.MetadataRecord{Bucket: "b", Key: key, Metadata: []byte(value), Clock: clock, Origin: "self"}
	if _, _, err := tc.store.replica.apply(record); err != nil {
		t.Fatalf("apply %s: %v", key, err)
	}
}

func localCopy(t *testing.T, tc *metadataTestCluster, key string) *rpc.MetadataRecord {
	t.Helper()
	record, err := tc.store.replica.read("b", key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return record
}

func TestSyncHandsACopyToItsOwnersAndDropsIt(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b", "c")
	key := keyOwnedWithout(t, tc.store, "self")
	applyLocal(t, tc, key, "v1", clockAt(time.Now()))
	tc.setSynced("self", 0)

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}

	for _, owner := range tc.store.owners("b", key) {
		if got := tc.peers[owner].value(key); got != "v1" {
			t.Fatalf("owner %s holds %q, want v1", owner, got)
		}
	}
	if localCopy(t, tc, key).Found {
		t.Fatal("the copy outside the owners was kept")
	}
	if synced := tc.store.cl.metadataSynced.Load(); synced != 1 {
		t.Fatalf("handed off layout %d, want 1", synced)
	}
}

func TestSyncWithAnOwnerDownStillHandsOffAtQuorum(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b", "c")
	key := keyOwnedWithout(t, tc.store, "self")
	applyLocal(t, tc, key, "v1", clockAt(time.Now()))
	tc.setSynced("self", 0)
	tc.setStatus(tc.store.owners("b", key)[0], StatusDown)

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if localCopy(t, tc, key).Found {
		t.Fatal("the copy was kept although a write quorum of owners holds it")
	}
	if synced := tc.store.cl.metadataSynced.Load(); synced != 1 {
		t.Fatalf("handed off layout %d, want 1", synced)
	}
}

func TestSyncBelowQuorumKeepsTheCopyAndTheHandoffOpen(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b", "c")
	key := keyOwnedWithout(t, tc.store, "self")
	applyLocal(t, tc, key, "v1", clockAt(time.Now()))
	tc.setSynced("self", 0)
	for _, owner := range tc.store.owners("b", key)[:2] {
		tc.setStatus(owner, StatusDown)
	}

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !localCopy(t, tc, key).Found {
		t.Fatal("the only reachable copy was dropped")
	}
	if synced := tc.store.cl.metadataSynced.Load(); synced != 0 {
		t.Fatalf("handed off layout %d with a record below quorum", synced)
	}
}

func TestSyncBringsAnOwnerUpToDate(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b")
	now := clockAt(time.Now())
	applyLocal(t, tc, "k", "new", now+10)
	tc.peers["a"].seed("k", "old", now)

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	for _, id := range []NodeID{"a", "b"} {
		if got := tc.peers[id].value("k"); got != "new" {
			t.Fatalf("owner %s holds %q, want new", id, got)
		}
	}
	if !localCopy(t, tc, "k").Found {
		t.Fatal("an owner dropped its own copy")
	}
}

func TestSyncStampsACopyWrittenBeforeVersions(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b")
	created := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	raw, err := json.Marshal(&storage.Metadatas{Key: "k", CreatedAt: created.UnixMilli()})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if err := (storage.LocalMetadataStore{}).PutRaw("b", "k", raw); err != nil {
		t.Fatalf("put legacy copy: %v", err)
	}

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	record := localCopy(t, tc, "k")
	if record.Clock != clockAt(created) || record.Origin != legacyMetadataOrigin {
		t.Fatalf("stamped ballot = %d/%q, want %d/%q", record.Clock, record.Origin, clockAt(created), legacyMetadataOrigin)
	}
	if !tc.peers["a"].holds("k") || !tc.peers["b"].holds("k") {
		t.Fatal("the stamped copy did not reach the other owners")
	}
}

func TestRestoredCopiesTheOwnersDeletedAreDropped(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b")
	now := clockAt(time.Now())
	applyLocal(t, tc, "deleted", "from-backup", now)
	applyLocal(t, tc, "kept", "v1", now)
	tc.peers["a"].seed("kept", "v1", now)
	tc.store.replica.restoring.Store(true)
	if err := database.LocalStore().PutSilent([]byte(metadataRestoredKey), []byte{}); err != nil {
		t.Fatalf("mark restored: %v", err)
	}

	if _, err := tc.store.GetRaw("b", "kept"); err != nil {
		t.Fatalf("read while restoring: %v", err)
	}
	if err := (metadataService{replica: tc.store.replica}).ScanMetadata("", "", func(*rpc.MetadataEntry) bool { return true }); err == nil {
		t.Fatal("a restored node served its copies before checking them")
	}

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if localCopy(t, tc, "deleted").Found {
		t.Fatal("a restored copy no other owner holds was kept")
	}
	if tc.peers["a"].holds("deleted") || tc.peers["b"].holds("deleted") {
		t.Fatal("a restored copy was sent back to the owners")
	}
	if !localCopy(t, tc, "kept").Found || !tc.peers["b"].holds("kept") {
		t.Fatal("a restored copy the owners hold was lost")
	}
	if tc.store.replica.restoring.Load() {
		t.Fatal("the restore check did not finish")
	}
	if exists, _ := database.LocalStore().Exist([]byte(metadataRestoredKey)); exists {
		t.Fatal("the restore marker is still set")
	}
}

func TestRestoredNodeWaitsForEveryOtherOwner(t *testing.T) {
	tc := startMetadataTestCluster(t, "self", "a", "b")
	applyLocal(t, tc, "k", "from-backup", clockAt(time.Now()))
	tc.store.replica.restoring.Store(true)
	tc.setStatus("b", StatusDown)

	if err := tc.runtime.SyncMetadata(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !localCopy(t, tc, "k").Found || !tc.store.replica.restoring.Load() {
		t.Fatal("a restored copy was judged without hearing from every owner")
	}
	if tc.peers["a"].holds("k") {
		t.Fatal("a restored copy was sent to an owner")
	}
}
