package s3

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestUploadRejectsWrongDigestAtEverySize(t *testing.T) {
	s := newS3TestServer(t)
	s.do(t, http.MethodPut, "/digests", "", nil).Body.Close()

	uploadID := s.initiateUpload(t, "/digests/parts")
	otherMD5 := md5.Sum([]byte("other"))
	digests := []struct {
		name   string
		header string
		value  string
	}{
		{name: "sha256"},
		{name: "md5", header: "Content-MD5", value: base64.StdEncoding.EncodeToString(otherMD5[:])},
		{name: "crc32", header: "x-amz-checksum-crc32", value: "AAAAAA=="},
	}
	targets := []struct {
		name  string
		path  string
		query string
	}{
		{name: "object", path: "/digests/object"},
		{name: "part", path: "/digests/parts", query: "partNumber=1&uploadId=" + uploadID},
	}

	for _, target := range targets {
		for _, digest := range digests {
			for _, size := range []int{100, 4096, 128 << 10, 128<<10 + 1, 256 << 10, 1 << 20, 5 << 20} {
				t.Run(fmt.Sprintf("%s %s %d", target.name, digest.name, size), func(t *testing.T) {
					body := bytes.Repeat([]byte{7}, size)
					signed := body
					if digest.header == "" {
						signed = []byte("another body")
					}

					req := s.sign(t, http.MethodPut, target.path, target.query, signed)
					if digest.header != "" {
						req.Header.Set(digest.header, digest.value)
					}
					req.Body = io.NopCloser(bytes.NewReader(body))
					req.ContentLength = int64(size)

					resp, err := s.client.Do(req)
					if err != nil {
						t.Fatalf("put: %v", err)
					}
					resp.Body.Close()
					if resp.StatusCode != http.StatusBadRequest {
						t.Fatalf("status=%d, want 400", resp.StatusCode)
					}
				})
			}
		}
	}

	get := s.do(t, http.MethodGet, "/digests/object", "", nil)
	get.Body.Close()
	if get.StatusCode != http.StatusNotFound {
		t.Fatalf("object stored after rejected uploads: status=%d", get.StatusCode)
	}
}

func TestUploadRejectsTruncatedBody(t *testing.T) {
	tests := []struct {
		name    string
		framing string
		payload string
	}{
		{name: "chunked transfer", framing: "Transfer-Encoding: chunked", payload: "1000\r\npartial content"},
		{name: "content length", framing: "Content-Length: 4096", payload: "partial content"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			s.do(t, http.MethodPut, "/truncated", "", nil).Body.Close()

			headers := http.Header{}
			headers.Set("X-Amz-Date", s.now.Format("20060102T150405Z"))
			headers.Set("X-Amz-Content-Sha256", PayloadUnsigned)
			authorization := s.authorization(http.MethodPut, "/truncated/k", "", headers)

			conn, err := net.Dial("tcp", s.host)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()

			fmt.Fprintf(conn, "PUT /truncated/k HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nX-Amz-Date: %s\r\nX-Amz-Content-Sha256: %s\r\n%s\r\n\r\n%s",
				s.host, authorization, headers.Get("X-Amz-Date"), PayloadUnsigned, tt.framing, tt.payload)
			if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatalf("close write: %v", err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))

			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status=%d, want 400", resp.StatusCode)
			}

			get := s.do(t, http.MethodGet, "/truncated/k", "", nil)
			get.Body.Close()
			if get.StatusCode != http.StatusNotFound {
				t.Fatalf("truncated upload stored: status=%d", get.StatusCode)
			}
		})
	}
}

func TestControlRequestRejectsWrongDigest(t *testing.T) {
	remove := []byte(`<Delete><Object><Key>k</Key></Object></Delete>`)
	cors := []byte(`<CORSConfiguration><CORSRule><AllowedOrigin>https://evil.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`)
	otherMD5 := md5.Sum([]byte("other"))

	tests := []struct {
		name   string
		method string
		query  string
		body   []byte
		signed []byte
		md5    string
	}{
		{name: "delete objects sha256", method: http.MethodPost, query: "delete=", body: remove, signed: []byte("another body")},
		{name: "delete objects md5", method: http.MethodPost, query: "delete=", body: remove, signed: remove, md5: base64.StdEncoding.EncodeToString(otherMD5[:])},
		{name: "cors sha256", method: http.MethodPut, query: "cors=", body: cors, signed: []byte("another body")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			s.do(t, http.MethodPut, "/control", "", nil).Body.Close()
			s.do(t, http.MethodPut, "/control/k", "", []byte("kept")).Body.Close()

			req := s.sign(t, tt.method, "/control", tt.query, tt.signed)
			if tt.md5 != "" {
				req.Header.Set("Content-MD5", tt.md5)
			}
			req.Body = io.NopCloser(bytes.NewReader(tt.body))
			req.ContentLength = int64(len(tt.body))
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if status, body := statusOf(t, resp); status != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", status, body)
			}

			if status, _ := statusOf(t, s.do(t, http.MethodGet, "/control/k", "", nil)); status != http.StatusOK {
				t.Fatalf("the object was deleted: status=%d", status)
			}
			if status, _ := statusOf(t, s.do(t, http.MethodGet, "/control", "cors=", nil)); status != http.StatusNotFound {
				t.Fatalf("the CORS rules were stored: status=%d", status)
			}
		})
	}
}
