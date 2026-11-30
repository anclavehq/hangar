package client

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/api/http/response"
)

func newTestClient(t *testing.T, server string) *Client {
	t.Helper()
	c, err := New(Options{Server: server})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestErrorResponsesBecomeAPIErrors(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		body           string
		retryAfter     string
		wantMessage    string
		wantCode       response.Code
		wantRetryAfter string
	}{
		{name: "json error body", status: http.StatusNotFound, body: `{"error":"bucket not found: ghost","code":"BucketNotFound"}`, wantMessage: "bucket not found: ghost", wantCode: response.CodeBucketNotFound},
		{name: "body without a code", status: http.StatusNotFound, body: `{"error":"bucket not found: ghost"}`, wantMessage: "bucket not found: ghost"},
		{name: "empty body falls back to the status text", status: http.StatusBadGateway, wantMessage: "Bad Gateway"},
		{name: "retry after is kept", status: http.StatusTooManyRequests, body: `{"error":"Too many failed authentication attempts"}`, retryAfter: "12", wantMessage: "Too many failed authentication attempts", wantRetryAfter: "12"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)

			_, err := newTestClient(t, server.URL).GetBucket("ghost")

			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want an *APIError", err)
			}
			if apiErr.Status != tt.status || apiErr.Code != tt.wantCode || apiErr.Message != tt.wantMessage || apiErr.RetryAfter != tt.wantRetryAfter {
				t.Errorf("APIError = %+v, want status %d code %q message %q retry after %q", apiErr, tt.status, tt.wantCode, tt.wantMessage, tt.wantRetryAfter)
			}
		})
	}
}

func TestRefusedConnectionIsReported(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := "http://" + ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}

	_, err = newTestClient(t, server).ListBuckets()

	var connErr *ConnectionError
	if !errors.As(err, &connErr) || !connErr.Refused {
		t.Fatalf("err = %v, want a refused *ConnectionError", err)
	}
}

func TestExplicitTokenWins(t *testing.T) {
	t.Setenv("HANGAR_ADMIN_TOKEN", "from-env")

	c, err := New(Options{Server: "http://127.0.0.1:1", Token: "from-flag"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.adminToken != "from-flag" || c.TokenSource() != "--token" {
		t.Errorf("token = %q from %q, want from-flag from --token", c.adminToken, c.TokenSource())
	}
}

func TestCAFileMustHoldACertificate(t *testing.T) {
	path := t.TempDir() + "/ca.pem"
	if err := os.WriteFile(path, []byte("not a certificate"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := New(Options{Server: "https://127.0.0.1:1", CAFile: path}); err == nil {
		t.Fatal("New accepted a CA file without a certificate")
	}
}
