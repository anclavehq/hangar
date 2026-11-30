package replication_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

const otherBucket = "other"

func (h *harness) healPass() {
	h.t.Helper()
	if err := replication.HealPassForTest(context.Background(), h.svc, srcBucket); err != nil {
		h.t.Fatalf("heal pass: %v", err)
	}
}

func targetState(t *testing.T, key, versionID, target string) (string, int64) {
	t.Helper()
	m, err := object.GetVersionMetadata(srcBucket, key, versionID)
	if err != nil {
		t.Fatalf("load %s@%s: %v", key, versionID, err)
	}
	for _, st := range m.ReplicationStates {
		if st.Target == target {
			return st.Status, st.Attempts
		}
	}
	return "", 0
}

// dropAllButLast writes count versions while replication is stopped, then lets a queue limit of
// one drop every event but the last: the dropped versions stay PENDING.
func (h *harness) dropAllButLast(count int) []string {
	h.t.Helper()
	h.stop()

	var versions []string
	for i := range count {
		versions = append(versions, h.put(fmt.Sprintf("k%d", i), "x").VersionID)
	}

	h.cfg.QueueLimit = 1
	h.restart()
	last := count - 1
	h.waitStatus(fmt.Sprintf("k%d", last), versions[last], object.ReplicationCompleted)
	h.drain()
	for i, v := range versions[:last] {
		if got := sourceStatus(srcBucket, fmt.Sprintf("k%d", i), v); got != object.ReplicationPending {
			h.t.Fatalf("k%d status after the queue limit = %q, want PENDING", i, got)
		}
	}
	return versions
}

func TestHealResendsEventsDroppedByTheQueueLimit(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})
	versions := h.dropAllButLast(4)

	h.cfg.HealGrace = time.Nanosecond
	h.cfg.HealInterval = 5 * time.Millisecond
	h.restart()

	for i, v := range versions {
		h.waitStatus(fmt.Sprintf("k%d", i), v, object.ReplicationCompleted)
		if _, err := targetVersion(fmt.Sprintf("k%d", i), v); err != nil {
			t.Fatalf("k%d missing on the target: %v", i, err)
		}
	}
	h.waitFor("a heal pass recorded", func() bool {
		st := h.status()
		return st.Heal.LastPassAt != nil && st.Heal.Resent >= uint64(len(versions)-1)
	})
}

func TestHealRetriesAFailedVersionOnceTheTargetAcceptsIt(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Nanosecond
	h.restart()
	h.configure(bucket.ReplicationRule{ID: "all"})

	h.proxy.reject.Store(true)
	v := h.put("k", "body").VersionID
	h.waitStatus("k", v, object.ReplicationFailed)
	h.drain()
	if status, attempts := targetState(t, "k", v, h.target.ARN); status != object.ReplicationFailed || attempts != 1 {
		t.Fatalf("state after the rejection = %s with %d attempts, want FAILED after 1", status, attempts)
	}

	h.healPass()
	if status, attempts := targetState(t, "k", v, h.target.ARN); status != object.ReplicationFailed || attempts != 2 {
		t.Fatalf("state after a heal pass against a rejecting target = %s with %d attempts, want FAILED after 2", status, attempts)
	}

	h.proxy.reject.Store(false)
	h.healPass()
	if status, attempts := targetState(t, "k", v, h.target.ARN); status != object.ReplicationCompleted || attempts != 0 {
		t.Fatalf("state after the target was fixed = %s with %d attempts, want COMPLETED", status, attempts)
	}
	if got := readTarget(t, "k", v); got != "body" {
		t.Fatalf("target body = %q, want body", got)
	}
}

func TestHealWaitsForTheRetryTimeOfARejectedVersion(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Hour
	h.restart()
	h.configure(bucket.ReplicationRule{ID: "all"})

	h.proxy.reject.Store(true)
	v := h.put("k", "body").VersionID
	h.waitStatus("k", v, object.ReplicationFailed)
	h.drain()
	puts := h.proxy.putsOf("k")

	for range 3 {
		h.healPass()
	}
	if got := h.proxy.putsOf("k"); got != puts {
		t.Fatalf("target got %d puts after the heal passes, want %d: a version is resent before its retry time", got, puts)
	}
	if status, attempts := targetState(t, "k", v, h.target.ARN); status != object.ReplicationFailed || attempts != 1 {
		t.Fatalf("state = %s with %d attempts, want FAILED after 1", status, attempts)
	}
}

func TestHealRetryDelayDoublesUpToADay(t *testing.T) {
	tests := []struct {
		attempts int64
		want     time.Duration
	}{
		{attempts: 1, want: 5 * time.Minute},
		{attempts: 2, want: 10 * time.Minute},
		{attempts: 4, want: 40 * time.Minute},
		{attempts: 9, want: 1280 * time.Minute},
		{attempts: 10, want: 24 * time.Hour},
		{attempts: 500, want: 24 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.attempts), func(t *testing.T) {
			got := replication.HealRetryAtForTest(5*time.Minute, tt.attempts)
			if got > tt.want || got < tt.want-time.Minute {
				t.Fatalf("retry in %s after %d attempts, want %s", got, tt.attempts, tt.want)
			}
		})
	}
}

func TestHealResumesFromItsCursor(t *testing.T) {
	defer replication.SetHealBudgetForTest(1, 1)()
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})
	versions := h.dropAllButLast(4)

	h.cfg.HealGrace = time.Nanosecond
	h.restart()

	for i, v := range versions[:len(versions)-1] {
		h.healPass()
		h.restart()

		key := fmt.Sprintf("k%d", i)
		if got := sourceStatus(srcBucket, key, v); got != object.ReplicationCompleted {
			t.Fatalf("%s status after pass %d = %q, want COMPLETED", key, i+1, got)
		}
		if next := fmt.Sprintf("k%d", i+1); i+1 < len(versions)-1 && sourceStatus(srcBucket, next, versions[i+1]) != object.ReplicationPending {
			t.Fatalf("%s sent before its pass: the pass did not stop at its budget", next)
		}
	}
	for i := range versions {
		if puts := h.proxy.putsOf(fmt.Sprintf("k%d", i)); puts != 1 {
			t.Fatalf("k%d sent %d times, want once", i, puts)
		}
	}
}

func TestHealIgnoresBucketsWithoutRules(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Nanosecond
	h.cfg.HealInterval = time.Millisecond
	h.restart()

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: otherBucket}); err != nil {
		t.Fatalf("create %s: %v", otherBucket, err)
	}
	h.put("k", "body")

	if names := h.svc.ConsumerNames(); len(names) != 0 {
		t.Fatalf("consumers without rules = %v, want none", names)
	}
	if err := replication.HealPassForTest(context.Background(), h.svc, srcBucket); err == nil {
		t.Fatal("a heal pass ran for a bucket without rules")
	}

	h.configure(bucket.ReplicationRule{ID: "all"})
	statuses, err := replication.Status("")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 1 || statuses[0].Bucket != srcBucket {
		t.Fatalf("statuses = %+v, want only %s", statuses, srcBucket)
	}
}
