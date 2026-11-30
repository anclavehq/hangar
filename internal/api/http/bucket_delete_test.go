package http

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/object"
)

func TestAdminDeleteBucketHonoursForce(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantStatus int
	}{
		{name: "without force a non-empty bucket is kept", query: "", wantStatus: http.StatusConflict},
		{name: "with force a non-empty bucket is deleted", query: "?force=true", wantStatus: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createBucket(t, "full")

			if _, err := object.PutObject(&object.PutObjectRequest{Bucket: "full", Key: "a.txt", Body: bytes.NewReader([]byte("hello")), ContentLength: 5}); err != nil {
				t.Fatalf("put object: %v", err)
			}

			resp := s.do(t, http.MethodDelete, "/admin/buckets/full"+tc.query, nil, "")
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("delete status=%d want=%d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
		})
	}
}
