package replication_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

var versionDeletes = bucket.ReplicationRule{ID: "all", VersionDeletes: true}

func (h *harness) deleteVersion(key, versionID string) {
	h.t.Helper()
	if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: key, VersionID: versionID}); err != nil {
		h.t.Fatalf("delete %s@%s: %v", key, versionID, err)
	}
}

func (h *harness) pendingDelete(key, versionID string) (bucket.PendingVersionDelete, bool) {
	h.t.Helper()
	pending, ok, err := bucket.GetPendingVersionDelete(srcBucket, h.target.ID, key, versionID)
	if err != nil {
		h.t.Fatalf("load pending delete of %s@%s: %v", key, versionID, err)
	}
	return pending, ok
}

func (h *harness) pendingDeletes() uint64 {
	h.t.Helper()
	count, err := bucket.CountPendingVersionDeletes(srcBucket, h.target.ID)
	if err != nil {
		h.t.Fatalf("count pending deletes: %v", err)
	}
	return count
}

func (h *harness) putReplicated(key string) string {
	h.t.Helper()
	v := h.put(key, "x").VersionID
	h.waitStatus(key, v, object.ReplicationCompleted)
	return v
}

func onTarget(key, versionID string) bool {
	_, err := targetVersion(key, versionID)
	return err == nil
}

func TestHealReplaysVersionDeletesDroppedByTheQueueLimit(t *testing.T) {
	h := newHarness(t)
	h.configure(versionDeletes)

	const count = 4
	var versions []string
	for i := range count {
		versions = append(versions, h.putReplicated(fmt.Sprintf("k%d", i)))
	}

	h.stop()
	for i, v := range versions {
		h.deleteVersion(fmt.Sprintf("k%d", i), v)
	}
	h.cfg.QueueLimit = 1
	h.restart()

	last := count - 1
	h.waitFor("the last delete sent", func() bool { return !onTarget(fmt.Sprintf("k%d", last), versions[last]) })
	h.drain()
	for i, v := range versions[:last] {
		if !onTarget(fmt.Sprintf("k%d", i), v) {
			t.Fatalf("k%d deleted on the target before the heal pass: the queue limit dropped nothing", i)
		}
	}
	if got := h.status().PendingDeletes; got != count-1 {
		t.Fatalf("pending_deletes after the queue limit = %d, want %d", got, count-1)
	}

	h.cfg.HealGrace = time.Nanosecond
	h.cfg.HealInterval = 5 * time.Millisecond
	h.restart()

	for i, v := range versions {
		key := fmt.Sprintf("k%d", i)
		h.waitFor(key+" deleted on the target", func() bool { return !onTarget(key, v) })
	}
	h.waitFor("no pending delete left", func() bool { return h.status().PendingDeletes == 0 })
}

// rejectVersionDelete replicates a version, then deletes it while the target refuses deletions
// with a 4xx that will not change on retry.
func (h *harness) rejectVersionDelete() string {
	h.t.Helper()
	h.configure(versionDeletes)
	v := h.putReplicated("k")

	h.proxy.rejectDeletes.Store(true)
	h.deleteVersion("k", v)
	h.waitFor("the rejected delete recorded", func() bool {
		pending, ok := h.pendingDelete("k", v)
		return ok && pending.Attempts == 1
	})
	h.drain()
	return v
}

func TestHealWaitsForTheRetryTimeOfARejectedVersionDelete(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Hour
	h.restart()
	v := h.rejectVersionDelete()
	deletes := h.proxy.deletesOf("k")

	h.proxy.rejectDeletes.Store(false)
	for range 3 {
		h.healPass()
	}

	if got := h.proxy.deletesOf("k"); got != deletes {
		t.Fatalf("target got %d deletes after the heal passes, want %d: a delete is resent before its retry time", got, deletes)
	}
	if pending, ok := h.pendingDelete("k", v); !ok || pending.Attempts != 1 {
		t.Fatalf("pending delete = %+v (present %v), want one attempt", pending, ok)
	}
	if !onTarget("k", v) {
		t.Fatal("version deleted on the target before its retry time")
	}
}

func TestHealRetriesARejectedVersionDeleteOnceTheTargetAcceptsIt(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Nanosecond
	h.restart()
	v := h.rejectVersionDelete()

	h.healPass()
	if pending, ok := h.pendingDelete("k", v); !ok || pending.Attempts != 2 {
		t.Fatalf("pending delete after a heal pass against a rejecting target = %+v (present %v), want two attempts", pending, ok)
	}

	h.proxy.rejectDeletes.Store(false)
	h.healPass()
	if _, ok := h.pendingDelete("k", v); ok {
		t.Fatal("pending delete kept after the target acknowledged it")
	}
	if onTarget("k", v) {
		t.Fatal("version still on the target after the heal pass")
	}
}

func TestVersionDeleteIsRecordedWithTheDeletionAndReplayedAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.configure(versionDeletes)
	v := h.putReplicated("k")

	h.stop()
	h.deleteVersion("k", v)
	if _, ok := h.pendingDelete("k", v); !ok {
		t.Fatal("no pending delete recorded with the deletion")
	}

	h.restart()
	h.waitFor("the delete replayed", func() bool { return !onTarget("k", v) })
	h.waitFor("the pending delete cleared", func() bool { return h.pendingDeletes() == 0 })
}

func TestVersionDeleteRecordedOnlyForRulesThatReplicateIt(t *testing.T) {
	tests := []struct {
		name  string
		rules []bucket.ReplicationRule
		key   string
		want  bool
	}{
		{name: "rule replicating version deletes", rules: []bucket.ReplicationRule{versionDeletes}, key: "k", want: true},
		{name: "rule without version deletes", rules: []bucket.ReplicationRule{{ID: "all", DeleteMarkers: true}}, key: "k"},
		{name: "prefix not matching", rules: []bucket.ReplicationRule{{ID: "logs", Prefix: "logs/", VersionDeletes: true}}, key: "k"},
		{name: "bucket without rules", key: "k"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			if tt.rules != nil {
				h.configure(tt.rules...)
			}
			v := h.put(tt.key, "x").VersionID

			h.stop()
			h.deleteVersion(tt.key, v)
			if _, got := h.pendingDelete(tt.key, v); got != tt.want {
				t.Fatalf("pending delete recorded = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPendingVersionDeletesGoWithTheirTarget(t *testing.T) {
	tests := []struct {
		name   string
		remove func(h *harness)
	}{
		{name: "bucket deleted", remove: func(h *harness) {
			if err := bucket.DeleteBucket(&bucket.DeleteBucketRequest{Name: srcBucket, Force: true}); err != nil {
				h.t.Fatalf("DeleteBucket: %v", err)
			}
		}},
		{name: "replication removed", remove: func(h *harness) {
			if err := replication.Unconfigure(srcBucket); err != nil {
				h.t.Fatalf("Unconfigure: %v", err)
			}
		}},
		{name: "rule disabled", remove: func(h *harness) {
			rule := versionDeletes
			rule.TargetARN = h.target.ARN
			if err := replication.Configure(context.Background(), srcBucket, bucket.ReplicationConfiguration{Rules: []bucket.ReplicationRule{rule}}); err != nil {
				h.t.Fatalf("Configure: %v", err)
			}
		}},
		{name: "version deletes turned off", remove: func(h *harness) {
			h.configure(bucket.ReplicationRule{ID: "all"})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.configure(versionDeletes)
			v := h.putReplicated("k")

			h.stop()
			h.deleteVersion("k", v)
			if got := h.pendingDeletes(); got != 1 {
				t.Fatalf("pending deletes before the removal = %d, want 1", got)
			}

			tt.remove(h)
			if got := h.pendingDeletes(); got != 0 {
				t.Fatalf("pending deletes after the removal = %d, want 0", got)
			}
		})
	}
}

func TestVersionRecreatedOnTheSourceIsNeverDeletedOnTheTarget(t *testing.T) {
	h := newHarness(t)
	h.configure(versionDeletes)
	v := h.putReplicated("k")

	h.stop()
	h.deleteVersion("k", v)
	if _, ok := h.pendingDelete("k", v); !ok {
		t.Fatal("no pending delete recorded with the deletion")
	}

	h.put("k", "back", func(r *object.PutObjectRequest) {
		r.Replica = &object.ReplicaSource{VersionID: v, ModTime: time.Now().UnixMilli()}
	})
	if _, ok := h.pendingDelete("k", v); ok {
		t.Fatal("pending delete kept after the version was written again")
	}

	h.cfg.HealGrace = time.Nanosecond
	h.restart()
	h.drain()
	h.healPass()
	if deletes := h.proxy.deletesOf("k"); deletes != 0 {
		t.Fatalf("target got %d deletes for a version the source holds again", deletes)
	}
	if !onTarget("k", v) {
		t.Fatal("version deleted on the target while the source holds it")
	}
}

func TestStartupSweepsPendingDeletesLeftByACrash(t *testing.T) {
	const goneBucket = "gone"

	tests := []struct {
		name    string
		bucket  string
		orphans func(h *harness, versionID string)
	}{
		{name: "rules changed before the sweep", bucket: srcBucket, orphans: func(h *harness, _ string) {
			rule := bucket.ReplicationRule{ID: "all", Enabled: true, TargetARN: h.target.ARN}
			if err := bucket.PutReplication(srcBucket, bucket.ReplicationConfiguration{Rules: []bucket.ReplicationRule{rule}}); err != nil {
				h.t.Fatalf("PutReplication: %v", err)
			}
		}},
		{name: "bucket deleted before the sweep", bucket: goneBucket, orphans: func(h *harness, versionID string) {
			records, err := bucket.NewVersionDeleteRecords(goneBucket, "k", versionID, []string{h.target.ID}, time.Now().UnixMilli())
			if err != nil {
				h.t.Fatalf("NewVersionDeleteRecords: %v", err)
			}
			if err := database.LocalStore().ApplyBatch(records.Ops()); err != nil {
				h.t.Fatalf("write orphan pending delete: %v", err)
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.configure(versionDeletes)
			v := h.putReplicated("k")

			h.stop()
			h.deleteVersion("k", v)
			tt.orphans(h, v)

			h.restart()
			if n, err := bucket.CountPendingVersionDeletes(tt.bucket, h.target.ID); err != nil || n != 0 {
				t.Fatalf("pending deletes of %s after the restart = %d (%v), want 0", tt.bucket, n, err)
			}
		})
	}
}

func TestPendingDeleteCountMatchesTheStore(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Nanosecond
	h.restart()
	h.configure(versionDeletes)

	var versions []string
	for i := range 4 {
		versions = append(versions, h.putReplicated(fmt.Sprintf("k%d", i)))
	}

	steps := []struct {
		name string
		do   func()
		want uint64
	}{
		{name: "rejected deletes", want: 2, do: func() {
			h.proxy.rejectDeletes.Store(true)
			h.deleteVersion("k0", versions[0])
			h.deleteVersion("k1", versions[1])
			h.drain()
		}},
		{name: "failed heal pass", want: 2, do: h.healPass},
		{name: "deletes written while stopped", want: 3, do: func() {
			h.stop()
			h.deleteVersion("k2", versions[2])
		}},
		{name: "restart", want: 3, do: func() {
			h.restart()
			h.drain()
		}},
		{name: "acknowledged by a heal pass", want: 0, do: func() {
			h.proxy.rejectDeletes.Store(false)
			h.healPass()
		}},
		{name: "acknowledged live", want: 0, do: func() {
			h.deleteVersion("k3", versions[3])
			h.drain()
		}},
		{name: "rejected again", want: 1, do: func() {
			h.proxy.rejectDeletes.Store(true)
			h.deleteVersion("k4", h.putReplicated("k4"))
			h.drain()
		}},
		{name: "cleaned up by a rule change", want: 0, do: func() {
			h.configure(bucket.ReplicationRule{ID: "all"})
		}},
	}

	for _, step := range steps {
		step.do()

		stored, err := bucket.CountPendingVersionDeletes(srcBucket, h.target.ID)
		if err != nil {
			t.Fatalf("%s: count stored pending deletes: %v", step.name, err)
		}
		if got := h.status().PendingDeletes; got != step.want || stored != step.want {
			t.Fatalf("%s: pending_deletes = %d, stored = %d, want %d", step.name, got, stored, step.want)
		}
	}
}
