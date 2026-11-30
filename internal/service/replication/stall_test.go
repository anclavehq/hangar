package replication_test

import (
	"net/http"
	"testing"

	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/object"
)

func (h *harness) deleteMarker(key string) string {
	h.t.Helper()
	marker, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: key})
	if err != nil {
		h.t.Fatalf("delete marker on %s: %v", key, err)
	}
	return marker.VersionID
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
