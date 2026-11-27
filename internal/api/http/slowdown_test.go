package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/storage"
)

func TestIngestBusyMapsTo503(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "busy")
	tok := s.createToken(t, "busy", []string{"read", "write"})

	resp := s.doAuth(t, http.MethodPost, "/busy/mpu.bin?uploads", tok, nil, "")
	var initOut struct {
		UploadID string `json:"upload_id"`
	}
	if err := json.Unmarshal(readBody(t, resp), &initOut); err != nil {
		t.Fatalf("init unmarshal: %v", err)
	}

	payload := bytes.Repeat([]byte("b"), storage.InlineMaxBytes+4096)

	tests := []struct {
		name string
		path string
	}{
		{name: "upload", path: "/busy/put.bin"},
		{name: "upload part", path: "/busy/mpu.bin?uploadId=" + initOut.UploadID + "&partNumber=1"},
	}

	restore := storage.SaturateIngestBuffersForTest(20 * time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPut, s.url+tc.path, bytes.NewReader(payload))
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Close = true
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("Authorization", "Bearer "+tok)

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body := readBody(t, resp)

			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", resp.StatusCode, body)
			}

			var out struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode %q: %v", body, err)
			}
			if out.Error != "Server busy, retry later" {
				t.Fatalf("error=%q", out.Error)
			}
		})
	}
}
