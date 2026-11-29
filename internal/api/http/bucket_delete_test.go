package http

import (
	"bytes"
	"io"
	"net/http"
	"testing"
)

func TestAdminDeleteBucketHonoursForce(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantStatus int
	}{
		{name: "without force a non-empty bucket is kept", query: "", wantStatus: http.StatusBadRequest},
		{name: "with force a non-empty bucket is deleted", query: "?force=true", wantStatus: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createBucket(t, "full")
			tok := s.createToken(t, "full", []string{"write"})

			upload := s.doAuth(t, http.MethodPut, "/full/a.txt", tok, bytes.NewReader([]byte("hello")), "application/octet-stream")
			upload.Body.Close()
			if upload.StatusCode != http.StatusOK {
				t.Fatalf("upload status=%d", upload.StatusCode)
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
