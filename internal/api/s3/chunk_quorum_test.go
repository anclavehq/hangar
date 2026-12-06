package s3

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

type quorumLostChunkStore struct {
	storage.ChunkStore
}

func (quorumLostChunkStore) PutRaw(hash string, _ []byte) error {
	return fmt.Errorf("chunk %s: %w: 1 copies stored, 2 required", hash, storage.ErrDrivesUnavailable)
}

func TestS3ChunkQuorumLossMapsToServiceUnavailable(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "quorum"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	uploadID := s.initiateUpload(t, "/quorum/mpu.bin")

	previous := storage.ActiveChunkStore()
	storage.SetChunkStore(quorumLostChunkStore{ChunkStore: previous})
	t.Cleanup(func() { storage.SetChunkStore(previous) })

	payload := bytes.Repeat([]byte("q"), storage.InlineMaxBytes+4096)

	tests := []struct {
		name string
		send func() *http.Response
	}{
		{name: "put object", send: func() *http.Response {
			return s.do(t, http.MethodPut, "/quorum/put.bin", "", payload)
		}},
		{name: "upload part", send: func() *http.Response {
			return s.do(t, http.MethodPut, "/quorum/mpu.bin", "partNumber=1&uploadId="+uploadID, payload)
		}},
		{name: "post object", send: func() *http.Response {
			body, contentType := buildPostPolicyForm(t, s.key.AccessKeyID, s.key.SecretKey, "quorum", "post.bin", payload)
			req, _ := http.NewRequest(http.MethodPost, s.url+"/quorum", body)
			req.Header.Set("Content-Type", contentType)
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("post: %v", err)
			}
			return resp
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.send()
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", resp.StatusCode, raw)
			}
			var got ErrorXML
			if err := xml.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode error body %q: %v", raw, err)
			}
			if got.Code != "ServiceUnavailable" {
				t.Fatalf("code=%q want ServiceUnavailable", got.Code)
			}
		})
	}
}
