package s3

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

const oversizedControlBody = 64 << 20

func writeOversizedBody(conn net.Conn, chunked bool, sent *atomic.Int64) {
	piece := bytes.Repeat([]byte("<"), 64<<10)
	for sent.Load() < oversizedControlBody {
		frame := piece
		if chunked {
			frame = append([]byte(fmt.Sprintf("%x\r\n", len(piece))), append(piece, '\r', '\n')...)
		}

		n, err := conn.Write(frame)
		sent.Add(int64(n))
		if err != nil {
			return
		}
	}

	if chunked {
		_, _ = conn.Write([]byte("0\r\n\r\n"))
	}
}

func (s *s3TestServer) sendOversizedControlRequest(t *testing.T, method, path, query string, chunked bool) (*http.Response, []byte, int64) {
	t.Helper()

	headers := http.Header{}
	headers.Set("X-Amz-Date", s.now.Format("20060102T150405Z"))
	headers.Set("X-Amz-Content-Sha256", PayloadUnsigned)

	conn, err := net.Dial("tcp", s.host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	var head bytes.Buffer
	fmt.Fprintf(&head, "%s %s?%s HTTP/1.1\r\nHost: %s\r\n", method, path, query, s.host)
	for name := range headers {
		fmt.Fprintf(&head, "%s: %s\r\n", name, headers.Get(name))
	}
	fmt.Fprintf(&head, "Authorization: %s\r\n", s.authorization(method, path, query, headers))
	if chunked {
		head.WriteString("Transfer-Encoding: chunked\r\n\r\n")
	} else {
		fmt.Fprintf(&head, "Content-Length: %d\r\n\r\n", oversizedControlBody)
	}
	if _, err := conn.Write(head.Bytes()); err != nil {
		t.Fatalf("write request head: %v", err)
	}

	var sent atomic.Int64
	writerDone := make(chan struct{})
	go func() {
		writeOversizedBody(conn, chunked, &sent)
		close(writerDone)
	}()

	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	_ = conn.Close()
	<-writerDone
	return resp, body, sent.Load()
}

func TestControlEndpointsRejectOversizedBodyWithoutFullRead(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ctlbucket"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	endpoints := []struct {
		name   string
		method string
		path   string
		query  string
	}{
		{name: "CompleteMultipartUpload", method: http.MethodPost, path: "/ctlbucket/obj", query: "uploadId=missing"},
		{name: "DeleteObjects", method: http.MethodPost, path: "/ctlbucket", query: "delete="},
		{name: "PutBucketCors", method: http.MethodPut, path: "/ctlbucket", query: "cors="},
		{name: "PutBucketEncryption", method: http.MethodPut, path: "/ctlbucket", query: "encryption="},
		{name: "PutBucketLifecycle", method: http.MethodPut, path: "/ctlbucket", query: "lifecycle="},
		{name: "PutObjectTagging", method: http.MethodPut, path: "/ctlbucket/obj", query: "tagging="},
		{name: "PutObjectRetention", method: http.MethodPut, path: "/ctlbucket/obj", query: "retention="},
		{name: "PutObjectLegalHold", method: http.MethodPut, path: "/ctlbucket/obj", query: "legal-hold="},
		{name: "PutObjectLockConfiguration", method: http.MethodPut, path: "/ctlbucket", query: "object-lock="},
		{name: "PutBucketLogging", method: http.MethodPut, path: "/ctlbucket", query: "logging="},
		{name: "PutBucketWebsite", method: http.MethodPut, path: "/ctlbucket", query: "website="},
		{name: "PutBucketAcl", method: http.MethodPut, path: "/ctlbucket", query: "acl="},
		{name: "PutObjectAcl", method: http.MethodPut, path: "/ctlbucket/obj", query: "acl="},
		{name: "PutBucketTagging", method: http.MethodPut, path: "/ctlbucket", query: "tagging="},
		{name: "PutBucketVersioning", method: http.MethodPut, path: "/ctlbucket", query: "versioning="},
	}

	for _, ep := range endpoints {
		for _, chunked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s chunked=%v", ep.name, chunked), func(t *testing.T) {
				resp, body, sent := s.sendOversizedControlRequest(t, ep.method, ep.path, ep.query, chunked)

				if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte("<Code>MaxMessageLengthExceeded</Code>")) {
					t.Fatalf("status=%d body=%s, want 400 MaxMessageLengthExceeded", resp.StatusCode, body)
				}
				if sent >= oversizedControlBody/2 {
					t.Fatalf("client pushed %d bytes before rejection, the server read the whole body", sent)
				}
			})
		}
	}
}
