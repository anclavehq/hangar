package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/object"
)

func TestAdminGetBucketReportsUsage(t *testing.T) {
	tests := []struct {
		name        string
		objects     []string
		wantObjects int64
		wantBytes   int64
	}{
		{name: "empty bucket", wantObjects: 0, wantBytes: 0},
		{name: "two objects", objects: []string{"a.txt", "b.txt"}, wantObjects: 2, wantBytes: 10},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createBucket(t, "usage")

			for _, key := range tt.objects {
				if _, err := object.PutObject(&object.PutObjectRequest{Bucket: "usage", Key: key, Body: bytes.NewReader([]byte("hello")), ContentLength: 5}); err != nil {
					t.Fatalf("put object %s: %v", key, err)
				}
			}

			resp := s.do(t, http.MethodGet, "/admin/buckets/usage", nil, "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d want 200", resp.StatusCode)
			}

			var got struct {
				Name  string `json:"name"`
				Usage *struct {
					Bytes   int64 `json:"bytes"`
					Objects int64 `json:"objects"`
				} `json:"usage"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got.Name != "usage" || got.Usage == nil {
				t.Fatalf("response = %+v, want the bucket with its usage", got)
			}
			if got.Usage.Objects != tt.wantObjects || got.Usage.Bytes != tt.wantBytes {
				t.Errorf("usage = %+v, want %d objects and %d bytes", *got.Usage, tt.wantObjects, tt.wantBytes)
			}
		})
	}
}
