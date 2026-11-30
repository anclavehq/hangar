package s3

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

const slowDownBodySize = storage.InlineMaxBytes + 4096

func TestS3IngestBusyMapsToSlowDown(t *testing.T) {
	allowSmallMultipartParts(t)
	s := newS3TestServer(t)
	enableMasterKey(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "busy"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	payload := bytes.Repeat([]byte("s"), slowDownBodySize)
	resp := s.do(t, http.MethodPut, "/busy/source.bin", "", payload)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("seed source: %d", resp.StatusCode)
	}

	uploadID := s.initiateUpload(t, "/busy/mpu.bin")

	tests := []struct {
		name    string
		method  string
		path    string
		query   string
		body    []byte
		headers map[string]string
	}{
		{name: "put object", method: http.MethodPut, path: "/busy/put.bin", body: payload},
		{name: "upload part", method: http.MethodPut, path: "/busy/mpu.bin", query: "partNumber=1&uploadId=" + uploadID, body: payload},
		{name: "copy object with re-encryption", method: http.MethodPut, path: "/busy/copy.bin", headers: map[string]string{
			"x-amz-copy-source":            "/busy/source.bin",
			"x-amz-server-side-encryption": "AES256",
		}},
		{name: "upload part copy", method: http.MethodPut, path: "/busy/mpu.bin", query: "partNumber=2&uploadId=" + uploadID, headers: map[string]string{
			"x-amz-copy-source": "/busy/source.bin",
		}},
	}

	restore := storage.SaturateIngestBuffersForTest(20 * time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := s.doOnFreshConnection(t, tc.method, tc.path, tc.query, tc.body, tc.headers)

			if status != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", status, raw)
			}

			var got ErrorXML
			if err := xml.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode error body %q: %v", raw, err)
			}
			if got.Code != "SlowDown" {
				t.Fatalf("code=%q want SlowDown", got.Code)
			}
		})
	}
}

func TestS3SlowDownClearsOnceBuffersFree(t *testing.T) {
	s := newS3TestServer(t)

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "busyfree"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	payload := bytes.Repeat([]byte("f"), slowDownBodySize)
	restore := storage.SaturateIngestBuffersForTest(20 * time.Millisecond)

	if status, raw := s.doOnFreshConnection(t, http.MethodPut, "/busyfree/a.bin", "", payload, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("saturated put status=%d want 503 body=%s", status, raw)
	}

	restore()

	if status, raw := s.doOnFreshConnection(t, http.MethodPut, "/busyfree/a.bin", "", payload, nil); status != http.StatusOK {
		t.Fatalf("put after release status=%d want 200 body=%s", status, raw)
	}
}

func (s *s3TestServer) doOnFreshConnection(t *testing.T, method, path, query string, body []byte, headers map[string]string) (int, []byte) {
	t.Helper()

	req := s.sign(t, method, path, query, body)
	req.Close = true
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s response: %v", method, path, err)
	}
	return resp.StatusCode, raw
}
