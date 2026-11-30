package replication_test

import (
	"fmt"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

func TestTargetOutageThenRecoveryDrainsInOrder(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	h.proxy.down.Store(true)
	var versions []string
	for i := range 3 {
		versions = append(versions, h.put("k", fmt.Sprintf("v%d", i)).VersionID)
	}
	h.waitStatus("k", versions[0], object.ReplicationFailed)
	if st := h.status(); st.Failed == 0 || st.LastError == "" || st.Backlog == 0 {
		t.Fatalf("status during outage = %+v, want failures and a backlog", st)
	}

	h.proxy.down.Store(false)
	for _, v := range versions {
		h.waitStatus("k", v, object.ReplicationCompleted)
	}
	h.drain()

	current, err := object.GetMetadata(dstBucket, "k")
	if err != nil || current.VersionID != versions[2] {
		t.Fatalf("target current = %+v, %v; want %s", current, err, versions[2])
	}
	if got := readTarget(t, "k", ""); got != "v2" {
		t.Fatalf("target current body = %q, want v2", got)
	}
}

func TestRestartConvergesWithoutLoss(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	h.stop()
	var versions []string
	for i := range 4 {
		versions = append(versions, h.put(fmt.Sprintf("k%d", i), "x").VersionID)
	}
	for i, v := range versions {
		if got := sourceStatus(srcBucket, fmt.Sprintf("k%d", i), v); got != object.ReplicationPending {
			t.Fatalf("k%d status before restart = %q, want PENDING", i, got)
		}
	}

	h.restart()
	for i, v := range versions {
		h.waitStatus(fmt.Sprintf("k%d", i), v, object.ReplicationCompleted)
	}
	for i, v := range versions {
		if _, err := targetVersion(fmt.Sprintf("k%d", i), v); err != nil {
			t.Fatalf("k%d missing on the target after restart: %v", i, err)
		}
	}
}

func TestExistingObjectsBackfillResumesFromCursor(t *testing.T) {
	defer replication.SetResyncBatchForTest(2)()
	h := newHarness(t)

	keys := []string{"a", "b", "c", "d"}
	ids := map[string]string{}
	for _, k := range keys {
		ids[k] = h.put(k, "body-"+k).VersionID
	}

	hold := "c"
	h.proxy.holdKey.Store(&hold)
	h.configure(bucket.ReplicationRule{ID: "all", ExistingObjects: true})
	<-h.proxy.held
	h.stop()
	h.proxy.holdKey.Store(nil)

	for _, k := range []string{"a", "b"} {
		if _, err := targetVersion(k, ids[k]); err != nil {
			t.Fatalf("%s not sent before the stop: %v", k, err)
		}
	}

	h.restart()
	for _, k := range keys {
		h.waitStatus(k, ids[k], object.ReplicationCompleted)
	}
	h.waitFor("resync done", func() bool {
		st := h.status()
		return st.Resync != nil && !st.Resync.Running
	})

	for _, k := range []string{"a", "b"} {
		if heads, puts := h.proxy.headsOf(k), h.proxy.putsOf(k); heads != 1 || puts != 1 {
			t.Fatalf("%s checked %d times and sent %d times, want once each: the resync did not resume from its cursor", k, heads, puts)
		}
	}
}

func TestResyncRestoresAWipedTarget(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all", DeleteMarkers: true})

	var versions []string
	for i := range 3 {
		versions = append(versions, h.put("k", fmt.Sprintf("v%d", i)).VersionID)
	}
	marker, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: "k"})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	versions = append(versions, marker.VersionID)
	other := h.put("other", "o").VersionID
	for _, v := range versions {
		h.waitStatus("k", v, object.ReplicationCompleted)
	}
	h.waitStatus("other", other, object.ReplicationCompleted)

	for _, v := range versions {
		if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: dstBucket, Key: "k", VersionID: v}); err != nil {
			t.Fatalf("wipe k@%s: %v", v, err)
		}
	}
	if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: dstBucket, Key: "other", VersionID: other}); err != nil {
		t.Fatalf("wipe other: %v", err)
	}

	if err := replication.Resync(srcBucket, h.target.ARN); err != nil {
		t.Fatalf("Resync: %v", err)
	}
	h.waitFor("resync done", func() bool {
		st := h.status()
		return st.Resync != nil && !st.Resync.Running
	})

	for _, v := range versions {
		if _, err := targetVersion("k", v); err != nil {
			t.Fatalf("k@%s not restored: %v", v, err)
		}
	}
	if _, err := targetVersion("other", other); err != nil {
		t.Fatalf("other not restored: %v", err)
	}

	current, err := object.GetMetadata(dstBucket, "k")
	if err != nil || current.VersionID != marker.VersionID {
		t.Fatalf("target current = %+v, %v; want the delete marker", current, err)
	}
	if st := h.status(); st.Resync.Sent != uint64(len(versions)+1) {
		t.Fatalf("resync = %+v, want %d versions sent", st.Resync, len(versions)+1)
	}
}
