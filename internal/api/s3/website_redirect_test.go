package s3

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

const redirectHeader = "X-Amz-Website-Redirect-Location"

func TestS3WebsiteRedirectLocationStored(t *testing.T) {
	tests := []struct {
		name  string
		write func(t *testing.T, s *s3TestServer)
		want  string
	}{
		{name: "put", write: func(t *testing.T, s *s3TestServer) {
			resp := doWithHeaders(t, s, http.MethodPut, "/redir/obj", "", []byte("body"), map[string]string{redirectHeader: "/new.html"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", resp.StatusCode)
			}
		}, want: "/new.html"},
		{name: "multipart", write: func(t *testing.T, s *s3TestServer) {
			uploadID := initiateUpload(t, s, "/redir/obj", map[string]string{redirectHeader: "https://example.com/"})
			etag := uploadPart(t, s, "/redir/obj", uploadID, 1, []byte("body"))
			completeUpload(t, s, "/redir/obj", uploadID, etag, nil, http.StatusOK)
		}, want: "https://example.com/"},
		{name: "copy drops the source value", write: func(t *testing.T, s *s3TestServer) {
			doWithHeaders(t, s, http.MethodPut, "/redir/src", "", []byte("body"), map[string]string{redirectHeader: "/old.html"})
			resp := doWithHeaders(t, s, http.MethodPut, "/redir/obj", "", nil, map[string]string{"x-amz-copy-source": "/redir/src"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("copy: %d", resp.StatusCode)
			}
		}, want: ""},
		{name: "copy takes the request value", write: func(t *testing.T, s *s3TestServer) {
			doWithHeaders(t, s, http.MethodPut, "/redir/src", "", []byte("body"), map[string]string{redirectHeader: "/old.html"})
			headers := map[string]string{"x-amz-copy-source": "/redir/src", redirectHeader: "/copied.html"}
			if resp := doWithHeaders(t, s, http.MethodPut, "/redir/obj", "", nil, headers); resp.StatusCode != http.StatusOK {
				t.Fatalf("copy: %d", resp.StatusCode)
			}
		}, want: "/copied.html"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "redir"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}
			tc.write(t, s)

			for _, method := range []string{http.MethodGet, http.MethodHead} {
				resp := s.do(t, method, "/redir/obj", "", nil)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: %d", method, resp.StatusCode)
				}
				if got := resp.Header.Get(redirectHeader); got != tc.want {
					t.Errorf("%s %s=%q want %q", method, redirectHeader, got, tc.want)
				}
			}
		})
	}
}

func TestS3WebsiteRedirectLocationRejectsBadValues(t *testing.T) {
	tests := []struct {
		name     string
		location string
	}{
		{name: "relative path", location: "page.html"},
		{name: "unsupported scheme", location: "ftp://example.com/"},
		{name: "too long", location: "/" + strings.Repeat("a", 2<<10)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "redir"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			req := s.sign(t, http.MethodPut, "/redir/obj", "", []byte("body"))
			req.Header.Set(redirectHeader, tc.location)
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "InvalidArgument") {
				t.Fatalf("status=%d body=%s; want 400 InvalidArgument", resp.StatusCode, body)
			}
		})
	}
}
