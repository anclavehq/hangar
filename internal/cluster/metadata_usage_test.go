package cluster

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestBucketUsageCountsEachObjectOnce(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	now := clockAt(time.Now())
	for _, peer := range tc.peers {
		peer.seed("k1", "1234", now)
		peer.seed("k2", "123456", now)
	}

	usage, err := tc.store.BucketUsage("b")
	if err != nil || usage.Objects != 2 || usage.Bytes != 10 {
		t.Fatalf("usage = %+v, %v; want 2 objects, 10 bytes", usage, err)
	}

	tc.setStatus("c", StatusDown)
	usage, err = tc.store.BucketUsage("b")
	if err != nil || usage.Objects != 2 || usage.Bytes != 10 {
		t.Fatalf("usage with a member down = %+v, %v; want 2 objects, 10 bytes", usage, err)
	}
}

func objectValue(t *testing.T, size int64) []byte {
	t.Helper()
	raw, err := json.Marshal(&storage.Metadatas{Key: "k", Size: size})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return raw
}

func startLedgerTestCluster(t *testing.T) *metadataTestCluster {
	t.Helper()
	tc := startMetadataTestCluster(t, "a", "b", "c")
	tc.runtime.usage = &usageLedger{db: database.LocalStore()}
	tc.store = NewClusteredMetadataStore(tc.runtime)
	return tc
}

func seedLedger(t *testing.T, tc *metadataTestCluster, bucket string) {
	t.Helper()
	ops, err := tc.store.UsageResetOps(bucket, true)
	if err != nil {
		t.Fatalf("reset ops: %v", err)
	}
	if err := database.LocalStore().ApplyBatch(ops); err != nil {
		t.Fatalf("apply reset ops: %v", err)
	}
}

func underLease(t *testing.T, tc *metadataTestCluster, key string, write func()) {
	t.Helper()
	unlock, err := tc.store.LockKey("b", key)
	if err != nil {
		t.Fatalf("lock %s: %v", key, err)
	}
	defer unlock()
	write()
}

func assertUsage(t *testing.T, tc *metadataTestCluster, objects, bytes int64) {
	t.Helper()
	usage, err := tc.store.BucketUsage("b")
	if err != nil || usage.Objects != objects || usage.Bytes != bytes {
		t.Fatalf("usage = %+v, %v; want %d objects, %d bytes", usage, err, objects, bytes)
	}
}

func TestLedgerCountsTheExactChangeOfEachWrite(t *testing.T) {
	tc := startLedgerTestCluster(t)
	seedLedger(t, tc, "b")

	underLease(t, tc, "k1", func() {
		if err := tc.store.PutRaw("b", "k1", objectValue(t, 100)); err != nil {
			t.Fatalf("put: %v", err)
		}
	})
	assertUsage(t, tc, 1, 100)

	underLease(t, tc, "k1", func() {
		if _, err := tc.store.GetRaw("b", "k1"); err != nil {
			t.Fatalf("read: %v", err)
		}
		if err := tc.store.PutRaw("b", "k1", objectValue(t, 250)); err != nil {
			t.Fatalf("overwrite: %v", err)
		}
	})
	assertUsage(t, tc, 1, 250)

	tc.setStatus("c", StatusDown)
	underLease(t, tc, "k2", func() {
		if err := tc.store.PutRaw("b", "k2", objectValue(t, 50)); err != nil {
			t.Fatalf("put with a member down: %v", err)
		}
	})
	assertUsage(t, tc, 2, 300)

	underLease(t, tc, "k1", func() {
		if _, err := tc.store.DeleteRaw("b", "k1"); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})
	assertUsage(t, tc, 1, 50)
}

func TestLedgerFallsBackToTheEstimateUntilCounted(t *testing.T) {
	tc := startLedgerTestCluster(t)
	now := clockAt(time.Now())
	for _, peer := range tc.peers {
		peer.seed("k1", "1234", now)
	}
	assertUsage(t, tc, 1, 4)

	if err := tc.store.reconcileBucketUsage("b"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if _, seeded, _ := tc.runtime.usage.total("b"); !seeded {
		t.Fatal("the reconciliation did not seed the ledger")
	}
}

func TestReconciliationCorrectsWritesTheLedgerMissed(t *testing.T) {
	tc := startLedgerTestCluster(t)
	seedLedger(t, tc, "b")
	for i, size := range []int64{10, 20, 30} {
		if err := tc.store.PutRaw("b", fmt.Sprintf("k%d", i), objectValue(t, size)); err != nil {
			t.Fatalf("put outside a lease: %v", err)
		}
	}
	assertUsage(t, tc, 0, 0)

	if err := tc.store.reconcileBucketUsage("b"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	assertUsage(t, tc, 3, 60)

	if err := tc.store.reconcileBucketUsage("b"); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	assertUsage(t, tc, 3, 60)
}

func TestBucketResetClearsEveryContribution(t *testing.T) {
	tc := startLedgerTestCluster(t)
	seedLedger(t, tc, "b")
	underLease(t, tc, "k1", func() {
		if err := tc.store.PutRaw("b", "k1", objectValue(t, 100)); err != nil {
			t.Fatalf("put: %v", err)
		}
	})

	ops, err := tc.store.UsageResetOps("b", false)
	if err != nil {
		t.Fatalf("reset ops: %v", err)
	}
	if err := database.LocalStore().ApplyBatch(ops); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if total, seeded, _ := tc.runtime.usage.total("b"); seeded || total != (storage.BucketUsage{}) {
		t.Fatalf("ledger after the bucket deletion = %+v (seeded %v), want empty", total, seeded)
	}
}

func TestLedgerFlushStoresPendingChangesOnce(t *testing.T) {
	tc := startLedgerTestCluster(t)
	seedLedger(t, tc, "b")
	underLease(t, tc, "k1", func() {
		if err := tc.store.PutRaw("b", "k1", objectValue(t, 100)); err != nil {
			t.Fatalf("put: %v", err)
		}
	})
	assertUsage(t, tc, 1, 100)

	ledger := tc.runtime.usage
	for range 2 {
		if err := ledger.flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
		assertUsage(t, tc, 1, 100)
	}

	stored, found, err := ledger.contribution(usageLedgerKey("b", usageNodePrefix+string(tc.store.cl.Self())))
	if err != nil || !found || stored != (storage.BucketUsage{Bytes: 100, Objects: 1}) {
		t.Fatalf("stored contribution = %+v (found %v, err %v), want 1 object of 100 bytes", stored, found, err)
	}
	if pending := ledger.pendingUnder(usageLedgerBucketPrefix("b")); pending != (storage.BucketUsage{}) {
		t.Fatalf("pending after the flush = %+v, want none", pending)
	}
}
