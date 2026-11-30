package replication_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

const (
	outageHealInterval = 15 * time.Minute
	outageDuration     = 2 * time.Hour
	outageRetries      = 20
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// startOutage runs the harness on a fake clock with a queue limit of one, takes the target down and
// lets the consumer retry the first change many times before a heal pass runs every heal interval
// for the whole outage.
func (h *harness) startOutage(rule bucket.ReplicationRule, change func() string) *fakeClock {
	h.t.Helper()

	clock := &fakeClock{now: time.Now()}
	h.cfg.Now = clock.Now
	h.cfg.QueueLimit = 1
	h.restart()
	h.configure(rule)

	h.proxy.down.Store(true)
	key := change()
	h.waitFor("the consumer retrying during the outage", func() bool {
		return h.proxy.putsOf(key)+h.proxy.deletesOf(key) >= outageRetries
	})

	for elapsed := time.Duration(0); elapsed < outageDuration; elapsed += outageHealInterval {
		clock.advance(outageHealInterval)
		_ = replication.HealPassForTest(context.Background(), h.svc, srcBucket)
	}
	return clock
}

// endOutage trims the retried change from the backlog with a newer one, brings the target back and
// lets the consumer deliver the newer change: only the heal pass can still send the trimmed one.
func (h *harness) endOutage(clock *fakeClock) {
	h.t.Helper()

	trimming := h.put("trimming", "x").VersionID
	h.waitFor("the newer change retried", func() bool { return h.proxy.putsOf("trimming") > 0 })

	h.proxy.down.Store(false)
	h.waitStatus("trimming", trimming, object.ReplicationCompleted)
	h.drain()

	clock.advance(outageHealInterval)
	h.healPass()
}

func TestHealResendsAVersionRetriedDuringAnOutageWithinOneInterval(t *testing.T) {
	h := newHarness(t)

	var v string
	clock := h.startOutage(bucket.ReplicationRule{ID: "all"}, func() string {
		v = h.put("k", "body").VersionID
		return "k"
	})
	h.endOutage(clock)

	if status, attempts := targetState(t, "k", v, h.target.ARN); status != object.ReplicationCompleted {
		t.Fatalf("k after recovery = %s with %d attempts, want COMPLETED one heal interval later", status, attempts)
	}
	if got := readTarget(t, "k", v); got != "body" {
		t.Fatalf("target body = %q, want body", got)
	}
}

func TestHealResendsAVersionDeleteRetriedDuringAnOutageWithinOneInterval(t *testing.T) {
	h := newHarness(t)
	h.configure(versionDeletes)
	v := h.putReplicated("k")

	clock := h.startOutage(versionDeletes, func() string {
		h.deleteVersion("k", v)
		return "k"
	})
	h.endOutage(clock)

	if pending, ok := h.pendingDelete("k", v); ok {
		t.Fatalf("version delete still pending after recovery: %+v, want sent one heal interval later", pending)
	}
	if onTarget("k", v) {
		t.Fatal("k still on the target after recovery")
	}
}
