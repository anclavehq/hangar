package http

import (
	"bytes"
	"io"
	"net/http"
	"testing"
)

func TestAdminBodyLimit(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "bodylimit")

	tests := []struct {
		name string
		path string
		size int
		want int
	}{
		{name: "admin json within limit", path: "/admin/buckets/bodylimit/public", size: 16, want: http.StatusBadRequest},
		{name: "admin json over limit", path: "/admin/buckets/bodylimit/public", size: 2 << 20, want: http.StatusRequestEntityTooLarge},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, http.MethodPut, tt.path, bytes.NewReader(bytes.Repeat([]byte("x"), tt.size)), "application/json")
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestSecurityHeaders(t *testing.T) {
	s := newTestServer(t)

	resp := s.do(t, http.MethodGet, "/status", nil, "")
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "default-src 'none'",
	}
	for header, value := range want {
		if got := resp.Header.Get(header); got != value {
			t.Errorf("%s=%q want=%q", header, got, value)
		}
	}
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("unexpected HSTS header")
	}
}
