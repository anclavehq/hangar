package s3

import (
	"bytes"
	"encoding/xml"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3CopyRequiresReadOnSource(t *testing.T) {
	s := newS3TestServer(t)
	for _, b := range []string{"cpsrc", "cpdst"} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: b}); err != nil {
			t.Fatalf("bucket %s: %v", b, err)
		}
	}

	resp := s.do(t, http.MethodPut, "/cpsrc/secret.txt", "", []byte("top secret"))
	resp.Body.Close()

	resp = s.do(t, http.MethodPost, "/cpdst/mp.bin", "uploads=", nil)
	var init InitiateMultipartUploadResult
	if err := xml.NewDecoder(resp.Body).Decode(&init); err != nil {
		t.Fatalf("decode init: %v", err)
	}
	resp.Body.Close()

	writeOnly, err := auth.CreateS3Key([]string{auth.PermWrite}, nil)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	s.key = writeOnly

	tests := []struct {
		name  string
		path  string
		query string
	}{
		{name: "copy object", path: "/cpdst/stolen.txt"},
		{name: "upload part copy", path: "/cpdst/mp.bin", query: "partNumber=1&uploadId=" + init.UploadID},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := s.sign(t, http.MethodPut, tc.path, tc.query, nil)
			req.Header.Set("x-amz-copy-source", "/cpsrc/secret.txt")
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != http.StatusForbidden {
				t.Fatalf("status=%d want 403 body=%s", r.StatusCode, body)
			}
		})
	}
}

func TestS3CORSHeadersOnAuthFailure(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "corsdeny"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	cfg, _ := xml.Marshal(CORSConfigurationXML{Rules: []CORSRuleXML{{
		AllowedOrigins: []string{"https://app.example.com"},
		AllowedMethods: []string{"GET", "PUT"},
	}}})
	resp := s.do(t, http.MethodPut, "/corsdeny", "cors=", cfg)
	resp.Body.Close()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "anonymous put", method: http.MethodPut, path: "/corsdeny/k"},
		{name: "anonymous get private bucket", method: http.MethodGet, path: "/corsdeny/k"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, s.url+tc.path, bytes.NewReader(nil))
			req.Header.Set("Origin", "https://app.example.com")
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			r.Body.Close()

			if r.StatusCode != http.StatusForbidden {
				t.Fatalf("status=%d want 403", r.StatusCode)
			}
			if got := r.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
				t.Fatalf("Access-Control-Allow-Origin=%q on 403", got)
			}
		})
	}
}

func TestS3MultipartFormSkipsSigV4OnlyForBucketPost(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "formskip"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	buf := &bytes.Buffer{}
	mw := multipart.NewWriter(buf)
	_ = mw.WriteField("key", "x")
	mw.Close()

	tests := []struct {
		name  string
		path  string
		query string
	}{
		{name: "object initiate multipart", path: "/formskip/obj", query: "uploads="},
		{name: "object complete multipart", path: "/formskip/obj", query: "uploadId=abc"},
		{name: "bucket delete objects", path: "/formskip", query: "delete="},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, s.url+tc.path+"?"+tc.query, bytes.NewReader(buf.Bytes()))
			req.Header.Set("Content-Type", mw.FormDataContentType())
			r, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			body, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "anonymous access denied") {
				t.Fatalf("status=%d body=%s want 403 from the sigv4 middleware", r.StatusCode, body)
			}
		})
	}
}
