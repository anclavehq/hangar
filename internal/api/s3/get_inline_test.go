package s3

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestS3GetObjectBodyAcrossInlineThreshold(t *testing.T) {
	tests := []struct {
		name       string
		size       int
		wantInline bool
	}{
		{name: "small inline object", size: 4 << 10, wantInline: true},
		{name: "inline object at the threshold", size: storage.InlineMaxBytes, wantInline: true},
		{name: "chunked object above the threshold", size: storage.InlineMaxBytes + 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "data"}); err != nil {
				t.Fatalf("seed bucket: %v", err)
			}

			payload := make([]byte, tc.size)
			if _, err := rand.Read(payload); err != nil {
				t.Fatalf("random payload: %v", err)
			}

			resp := s.do(t, http.MethodPut, "/data/obj", "", payload)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("put status=%d", resp.StatusCode)
			}

			m, err := storage.GetMetadataFromBucket("data", "obj")
			if err != nil {
				t.Fatalf("metadata: %v", err)
			}
			if gotInline := m.InlineID != ""; gotInline != tc.wantInline {
				t.Fatalf("inline=%v want %v", gotInline, tc.wantInline)
			}

			resp = s.do(t, http.MethodGet, "/data/obj", "", nil)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("get status=%d body=%s", resp.StatusCode, body)
			}
			if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(tc.size) {
				t.Fatalf("Content-Length=%s want %d", got, tc.size)
			}
			if !bytes.Equal(body, payload) {
				t.Fatalf("body mismatch: got %d bytes want %d", len(body), len(payload))
			}
		})
	}
}

func TestS3GetObjectMissingInlinePayloadFails(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "data"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	resp := s.do(t, http.MethodPut, "/data/obj", "", []byte("inline body"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d", resp.StatusCode)
	}

	m, err := storage.GetMetadataFromBucket("data", "obj")
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if err := database.LocalStore().Delete([]byte("inline:" + m.InlineID)); err != nil {
		t.Fatalf("drop inline payload: %v", err)
	}

	resp = s.do(t, http.MethodGet, "/data/obj", "", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500 body=%s", resp.StatusCode, body)
	}
	if !bytes.Contains(body, []byte("<Code>InternalError</Code>")) {
		t.Fatalf("body=%s want InternalError", body)
	}
}
