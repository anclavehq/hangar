package s3

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
)

type unreachableKMS struct {
	sse.LocalBackend
}

func (unreachableKMS) GenerateDataKey(context.Context, string, []byte) (sse.DataKey, error) {
	return sse.DataKey{}, fmt.Errorf("vault: dial: %w", sse.ErrKMSUnavailable)
}

func (unreachableKMS) Decrypt(context.Context, string, []byte, []byte) ([]byte, error) {
	return nil, fmt.Errorf("vault: dial: %w", sse.ErrKMSUnavailable)
}

func TestS3SSEKMSUnreachableReturns503(t *testing.T) {
	s := newS3TestServer(t)
	enableMasterKey(t)
	seedKMSBucket(t, "kmsdown")

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/kmsdown/before", "", []byte("secret"), map[string]string{"x-amz-server-side-encryption": "aws:kms"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d body=%s", resp.StatusCode, raw)
	}

	sse.Install(unreachableKMS{})
	t.Cleanup(func() { sse.Install(nil) })

	tests := []struct {
		method  string
		path    string
		headers map[string]string
	}{
		{method: http.MethodPut, path: "/kmsdown/after", headers: map[string]string{"x-amz-server-side-encryption": "AES256"}},
		{method: http.MethodGet, path: "/kmsdown/before"},
	}

	for _, tc := range tests {
		t.Run(tc.method, func(t *testing.T) {
			resp, raw := s.doWithHeaders(t, tc.method, tc.path, "", []byte("secret"), tc.headers)
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), "<Code>ServiceUnavailable</Code>") {
				t.Fatalf("%s %s status=%d body=%s want 503 ServiceUnavailable", tc.method, tc.path, resp.StatusCode, raw)
			}
		})
	}
}

func TestS3SSETamperedDataKeyReturns500(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
	}{
		{name: "sse-s3", headers: map[string]string{"x-amz-server-side-encryption": "AES256"}},
		{name: "sse-kms", headers: map[string]string{"x-amz-server-side-encryption": "aws:kms"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)
			seedKMSBucket(t, "tampered")

			for _, key := range []string{"src", "dst"} {
				if resp, raw := s.doWithHeaders(t, http.MethodPut, "/tampered/"+key, "", []byte("secret "+key), tt.headers); resp.StatusCode != http.StatusOK {
					t.Fatalf("put %s status=%d body=%s", key, resp.StatusCode, raw)
				}
			}

			src, err := object.GetMetadata("tampered", "src")
			if err != nil {
				t.Fatalf("src metadata: %v", err)
			}
			dst, err := object.GetMetadata("tampered", "dst")
			if err != nil {
				t.Fatalf("dst metadata: %v", err)
			}
			dst.SSESealedKey, dst.SSEKeyCheck = src.SSESealedKey, src.SSEKeyCheck
			if err := storage.StoreMetadataInBucket("tampered", dst); err != nil {
				t.Fatalf("store tampered metadata: %v", err)
			}

			resp, raw := s.doWithHeaders(t, http.MethodGet, "/tampered/dst", "", nil, nil)
			if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(raw), "<Code>InternalError</Code>") {
				t.Fatalf("status=%d body=%s want 500 InternalError", resp.StatusCode, raw)
			}
			if strings.Contains(string(raw), "data key") || strings.Contains(string(raw), "kms") {
				t.Fatalf("error body exposes internal details: %s", raw)
			}
		})
	}
}
