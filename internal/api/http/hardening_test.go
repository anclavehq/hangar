package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPublicBucketAnonymousScope(t *testing.T) {
	s := newTestServer(t)

	body, _ := json.Marshal(map[string]any{"public": true})
	resp := s.do(t, http.MethodPut, "/admin/buckets/pubscope", bytes.NewReader(body), "application/json")
	resp.Body.Close()

	tok := s.createToken(t, "pubscope", []string{"write"})
	resp = s.doAuth(t, http.MethodPut, "/pubscope/a.txt", tok, bytes.NewReader([]byte("hello")), "application/octet-stream")
	resp.Body.Close()

	tests := []struct {
		name string
		path string
		want int
	}{
		{name: "plain object read", path: "/pubscope/a.txt", want: http.StatusOK},
		{name: "versions listing", path: "/pubscope/a.txt?versions", want: http.StatusUnauthorized},
		{name: "specific version", path: "/pubscope/a.txt?versionId=abc", want: http.StatusUnauthorized},
		{name: "multipart parts listing", path: "/pubscope/a.txt?uploadId=abc", want: http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, http.MethodGet, tt.path, nil, "")
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.want)
			}
		})
	}
}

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

func TestCompleteMultipartBodyLimit(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "mpulimit")
	tok := s.createToken(t, "mpulimit", []string{"write"})

	resp := s.doAuth(t, http.MethodPost, "/mpulimit/k?uploadId=x", tok, bytes.NewReader(bytes.Repeat([]byte("x"), 2<<20)), "application/json")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d want=%d", resp.StatusCode, http.StatusRequestEntityTooLarge)
	}
}

func TestKeyValidation(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "keyval")
	tok := s.createToken(t, "keyval", []string{"write"})

	tests := []struct {
		name string
		key  string
		want int
	}{
		{name: "normal key", key: "dir/file.txt", want: http.StatusOK},
		{name: "NUL byte", key: "a%00b", want: http.StatusBadRequest},
		{name: "control char", key: "a%0Ab", want: http.StatusBadRequest},
		{name: "too long", key: strings.Repeat("a", 1025), want: http.StatusBadRequest},
		{name: "max length", key: strings.Repeat("a", 1024), want: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.doAuth(t, http.MethodPut, "/keyval/"+tt.key, tok, bytes.NewReader([]byte("d")), "application/octet-stream")
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestContentDispositionEncodesFilename(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "cdisp")
	tok := s.createToken(t, "cdisp", []string{"write", "read"})

	tests := []struct {
		name         string
		key          string
		wantContains string
		wantAbsent   string
	}{
		{name: "ascii", key: "dir/plain.txt", wantContains: `filename=plain.txt`},
		{name: "quote injection", key: `x"; foo=bar.txt`, wantContains: `filename="x\"; foo=bar.txt"`},
		{name: "non ascii", key: "café.txt", wantContains: "filename*=utf-8''caf%C3%A9.txt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := "/cdisp/" + (&url.URL{Path: tt.key}).EscapedPath()
			resp := s.doAuth(t, http.MethodPut, path, tok, bytes.NewReader([]byte("d")), "application/octet-stream")
			resp.Body.Close()

			resp = s.doAuth(t, http.MethodGet, path, tok, nil, "")
			defer resp.Body.Close()
			got := resp.Header.Get("Content-Disposition")
			if !strings.Contains(got, tt.wantContains) {
				t.Fatalf("Content-Disposition=%q want substring %q", got, tt.wantContains)
			}
		})
	}
}

func TestDeleteTokenRequiresMatchingBucket(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "tokowner")
	s.createBucket(t, "tokother")
	tok := s.createToken(t, "tokowner", []string{"read"})
	id := strings.SplitN(tok, ".", 2)[0]

	tests := []struct {
		name string
		path string
		want int
	}{
		{name: "other bucket is not found", path: "/admin/buckets/tokother/tokens/" + id, want: http.StatusNotFound},
		{name: "owning bucket revokes", path: "/admin/buckets/tokowner/tokens/" + id, want: http.StatusNoContent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, http.MethodDelete, tt.path, nil, "")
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
