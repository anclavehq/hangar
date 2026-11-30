package replication_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
)

func (h *harness) deleteMarker(key string) string {
	h.t.Helper()
	marker, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: key})
	if err != nil {
		h.t.Fatalf("delete marker on %s: %v", key, err)
	}
	return marker.VersionID
}

func (h *harness) awaitHeld() {
	h.t.Helper()
	select {
	case <-h.proxy.held:
	case <-time.After(waitTimeout):
		h.t.Fatal("timed out waiting for the held request")
	}
}

func TestPermanentServerErrorLeavesTheVersionFailedWithoutHoldingUpOtherKeys(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{name: "not implemented", status: http.StatusNotImplemented},
		{name: "http version not supported", status: http.StatusHTTPVersionNotSupported},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Concurrency = 1
			h.restart()
			h.configure(bucket.ReplicationRule{ID: "all", DeleteMarkers: true})
			h.putReplicated("gone")
			h.proxy.sseStatus.Store(int32(tt.status))

			h.stop()
			sealed := h.put("sealed", "secret", func(r *object.PutObjectRequest) { r.SSE = &object.SSERequest{Algorithm: object.SSEAlgoS3} }).VersionID
			plain := h.put("plain", "body").VersionID
			marker := h.deleteMarker("gone")
			h.restart()

			h.waitStatus("plain", plain, object.ReplicationCompleted)
			h.waitStatus("gone", marker, object.ReplicationCompleted)
			later := h.put("later", "x").VersionID
			h.waitStatus("later", later, object.ReplicationCompleted)
			h.drain()

			if got := sourceStatus(srcBucket, "sealed", sealed); got != object.ReplicationFailed {
				t.Fatalf("sealed status = %q, want FAILED", got)
			}
			if puts := h.proxy.putsOf("sealed"); puts != 1 {
				t.Fatalf("sealed sent %d times, want once: a %d answer was retried", puts, tt.status)
			}
			if st := h.status(); st.LastError == "" {
				t.Fatalf("status = %+v, want the target error in last_error", st)
			}
		})
	}
}

func TestChangeALiveTargetKeepsFailingIsLeftForTheHealPass(t *testing.T) {
	tests := []struct {
		name   string
		change func(h *harness) func() bool
		hits   func(h *harness) int
	}{
		{
			name: "version",
			change: func(h *harness) func() bool {
				h.stop()
				v := h.put("bad", "body").VersionID
				return func() bool { return sourceStatus(srcBucket, "bad", v) == object.ReplicationCompleted }
			},
			hits: func(h *harness) int { return h.proxy.putsOf("bad") },
		},
		{
			name: "delete marker",
			change: func(h *harness) func() bool {
				h.putReplicated("bad")
				h.stop()
				marker := h.deleteMarker("bad")
				return func() bool { return sourceStatus(srcBucket, "bad", marker) == object.ReplicationCompleted }
			},
			hits: func(h *harness) int { return h.proxy.deletesOf("bad") },
		},
		{
			name: "version delete",
			change: func(h *harness) func() bool {
				v := h.putReplicated("bad")
				h.stop()
				h.deleteVersion("bad", v)
				return func() bool {
					_, pending := h.pendingDelete("bad", v)
					return !pending && !onTarget("bad", v)
				}
			},
			hits: func(h *harness) int { return h.proxy.deletesOf("bad") },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Concurrency = 2
			h.cfg.HealGrace = time.Nanosecond
			h.restart()
			h.configure(bucket.ReplicationRule{ID: "all", DeleteMarkers: true, VersionDeletes: true})

			reached := tt.change(h)
			other := h.put("other", "x").VersionID
			bad, hold := "bad", "other"
			h.proxy.failKey.Store(&bad)
			h.proxy.failStatus.Store(http.StatusInternalServerError)
			h.proxy.holdKey.Store(&hold)
			h.restart()

			h.awaitHeld()
			h.waitFor("bad failing twice", func() bool { return h.status().Failed >= 2 })
			h.proxy.holdKey.Store(nil)
			h.proxy.release <- struct{}{}

			h.waitStatus("other", other, object.ReplicationCompleted)
			later := h.put("later", "x").VersionID
			h.waitStatus("later", later, object.ReplicationCompleted)
			h.drain()

			if got := tt.hits(h); got < 5 {
				t.Fatalf("bad sent %d times before the stream gave up on it, want at least 5", got)
			}
			if reached() {
				t.Fatal("bad reached the target although every send failed")
			}

			h.proxy.failKey.Store(nil)
			h.healPass()
			if !reached() {
				t.Fatal("bad not sent by the heal pass once the target accepts it")
			}
		})
	}
}

func TestLoneChangeALiveTargetKeepsFailingIsLeftForTheHealPassAfterAProbe(t *testing.T) {
	h := newHarness(t)
	h.cfg.HealGrace = time.Nanosecond
	h.restart()
	h.configure(bucket.ReplicationRule{ID: "all"})

	bad := "bad"
	h.proxy.failKey.Store(&bad)
	headsBefore := h.proxy.bucketHeads()
	h.proxy.failStatus.Store(http.StatusInternalServerError)
	v := h.put("bad", "body").VersionID
	h.drain()

	if got := h.proxy.putsOf("bad"); got != 6 {
		t.Fatalf("bad sent %d times before the stream gave up on it, want 5 then one after the probe", got)
	}
	if got := h.proxy.bucketHeads() - headsBefore; got != 1 {
		t.Fatalf("target probed %d times, want once", got)
	}
	if got := sourceStatus(srcBucket, "bad", v); got != object.ReplicationFailed {
		t.Fatalf("bad status = %q, want FAILED", got)
	}

	h.proxy.failKey.Store(nil)
	h.healPass()
	h.waitStatus("bad", v, object.ReplicationCompleted)
	if got := readTarget(t, "bad", v); got != "body" {
		t.Fatalf("target body = %q, want body", got)
	}
}

func TestTargetOutageNeverGivesUpOnAChange(t *testing.T) {
	h := newHarness(t)
	h.cfg.Concurrency = 8
	h.restart()
	h.configure(bucket.ReplicationRule{ID: "all", DeleteMarkers: true})
	h.putReplicated("warm")
	h.drain()

	h.stop()
	h.proxy.down.Store(true)
	headsBefore := h.proxy.bucketHeads()
	first := h.put("k", "one").VersionID
	second := h.put("k", "two").VersionID
	others := map[string]string{}
	for i := range 3 {
		key := fmt.Sprintf("o%d", i)
		others[key] = h.put(key, "x").VersionID
	}
	marker := h.deleteMarker("warm")
	h.restart()

	h.waitFor("every change retried past the give-up threshold", func() bool {
		if h.proxy.putsOf("k") < 10 || h.proxy.deletesOf("warm") < 10 {
			return false
		}
		for key := range others {
			if h.proxy.putsOf(key) < 10 {
				return false
			}
		}
		return true
	})
	if got := h.proxy.bucketHeads() - headsBefore; got == 0 {
		t.Fatal("target never probed once the changes reached the give-up threshold")
	}
	if st := h.status(); st.Backlog != 6 {
		t.Fatalf("backlog during the outage = %d, want all 6 changes still queued", st.Backlog)
	}

	h.proxy.down.Store(false)
	h.waitStatus("k", first, object.ReplicationCompleted)
	h.waitStatus("k", second, object.ReplicationCompleted)
	h.waitStatus("warm", marker, object.ReplicationCompleted)
	for key, v := range others {
		h.waitStatus(key, v, object.ReplicationCompleted)
	}
	h.drain()

	if got := readTarget(t, "k", ""); got != "two" {
		t.Fatalf("target current body of k = %q, want two", got)
	}
}
