package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/storage"
)

func TestObjectHashIdenticalAcrossUploadPaths(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "inline", size: 2048},
		{name: "chunked", size: storage.InlineMaxBytes + 2048},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createBucket(t, "hashes")
			tok := s.createToken(t, "hashes", []string{"read", "write"})

			body := bytes.Repeat([]byte("object hash parity "), tc.size/19+1)[:tc.size]

			resp := s.doAuth(t, http.MethodPut, "/hashes/native", tok, bytes.NewReader(body), "application/octet-stream")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("upload status=%d body=%s", resp.StatusCode, readBody(t, resp))
			}
			var uploaded struct {
				ObjectHash string `json:"object_hash"`
			}
			if err := json.Unmarshal(readBody(t, resp), &uploaded); err != nil {
				t.Fatalf("upload unmarshal: %v", err)
			}

			if _, err := object.PutObject(&object.PutObjectRequest{Bucket: "hashes", Key: "s3", Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
				t.Fatalf("deferred PutObject: %v", err)
			}

			resp = s.doAuth(t, http.MethodGet, "/hashes", tok, nil, "")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("list status=%d", resp.StatusCode)
			}
			var listed object.ListObjectsResponse
			if err := json.Unmarshal(readBody(t, resp), &listed); err != nil {
				t.Fatalf("list unmarshal: %v", err)
			}

			if uploaded.ObjectHash == "" {
				t.Fatal("upload returned an empty object_hash")
			}
			if listed.Count != 2 {
				t.Fatalf("listed %d objects want 2", listed.Count)
			}
			for _, o := range listed.Objects {
				if o.ObjectHash != uploaded.ObjectHash {
					t.Fatalf("listed %s object_hash=%q want %s", o.Key, o.ObjectHash, uploaded.ObjectHash)
				}
			}
		})
	}
}
