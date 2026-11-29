package s3

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sowahq/hangar/internal/service/sse"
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
