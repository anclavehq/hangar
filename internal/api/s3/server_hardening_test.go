package s3

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/ioutils"
)

var testNow = time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)

func freeAddr(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func waitListening(t *testing.T, addr string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server on %s never started listening", addr)
}

type listeningS3Server struct {
	*s3TestServer
	serveErr chan error
}

func startListeningS3Server(t *testing.T, app *fiber.App, timeouts ioutils.ConnTimeouts) *listeningS3Server {
	t.Helper()

	addr := freeAddr(t)
	serveErr := make(chan error, 1)
	go func() { serveErr <- listenWithTimeouts(app, addr, timeouts) }()
	waitListening(t, addr)

	k, err := auth.CreateS3Key([]string{auth.PermAdmin}, nil)
	if err != nil {
		t.Fatalf("create s3 key: %v", err)
	}

	s := &s3TestServer{app: app, url: "http://" + addr, host: addr, now: testNow, key: k}
	s.client = &http.Client{
		Timeout:   10 * time.Second,
		Transport: &resigningTransport{server: s, base: http.DefaultTransport},
	}

	ls := &listeningS3Server{s3TestServer: s, serveErr: serveErr}
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(time.Second)
	})
	return ls
}

func TestS3ShutdownStopsListener(t *testing.T) {
	tests := []struct {
		name string
		base string
	}{
		{name: "path style", base: ""},
		{name: "virtual host", base: "vh.test"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			config.ServerConfig().S3.VirtualHostBase = tt.base
			t.Cleanup(func() { config.ServerConfig().S3.VirtualHostBase = "" })

			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "shutbucket"}); err != nil {
				t.Fatalf("seed bucket: %v", err)
			}

			app := NewRouter(func() time.Time { return testNow })
			s := startListeningS3Server(t, app, ioutils.DefaultConnTimeouts)

			path := "/shutbucket"
			req := s.sign(t, http.MethodHead, path, "", nil)
			if tt.base != "" {
				req = s.sign(t, http.MethodHead, "/", "", nil)
				req.Host = "shutbucket." + tt.base
				req.Header.Set("Host", req.Host)
				req.Header.Del(testResignAuthHeader)
				req.Header.Set("Authorization", s.authorizationForHost(http.MethodHead, "/", req.Host, req.Header))
			}

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("head bucket: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("head bucket status=%d", resp.StatusCode)
			}

			if err := app.ShutdownWithTimeout(2 * time.Second); err != nil {
				t.Fatalf("shutdown: %v", err)
			}

			select {
			case err := <-s.serveErr:
				if err != nil {
					t.Fatalf("listen returned %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("S3 listener still serving after shutdown")
			}

			if conn, err := net.DialTimeout("tcp", s.host, time.Second); err == nil {
				conn.Close()
				t.Fatalf("S3 port still accepts connections after shutdown")
			}
		})
	}
}

func (s *s3TestServer) authorizationForHost(method, path, host string, headers http.Header) string {
	saved := s.host
	s.host = host
	defer func() { s.host = saved }()

	return s.authorization(method, path, "", headers)
}

type trickleReader struct {
	head  []byte
	tail  []byte
	step  int
	pause time.Duration
}

func (r *trickleReader) Read(p []byte) (int, error) {
	if len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]
		return n, nil
	}

	if len(r.tail) == 0 {
		return 0, io.EOF
	}

	time.Sleep(r.pause)
	n := copy(p[:min(len(p), r.step)], r.tail)
	r.tail = r.tail[n:]
	return n, nil
}

func TestS3ConnectionDeadlines(t *testing.T) {
	testutil.SetupServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "slowbucket"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	timeouts := ioutils.ConnTimeouts{Progress: 400 * time.Millisecond, HeaderRead: 700 * time.Millisecond}
	app := NewRouter(func() time.Time { return testNow })
	s := startListeningS3Server(t, app, timeouts)

	t.Run("slowloris headers are cut at the header timeout", func(t *testing.T) {
		conn, err := net.Dial("tcp", s.host)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()

		start := time.Now()
		closed := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, conn)
			close(closed)
		}()

		fmt.Fprintf(conn, "GET /slowbucket HTTP/1.1\r\nHost: %s\r\n", s.host)
		for i := 0; i < 40; i++ {
			select {
			case <-closed:
				if elapsed := time.Since(start); elapsed > 2*time.Second {
					t.Fatalf("connection closed after %v, want about %v", elapsed, timeouts.HeaderRead)
				}
				return
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := conn.Write([]byte("X")); err != nil {
				return
			}
		}
		t.Fatalf("slowloris connection still open after %v", time.Since(start))
	})

	t.Run("stalled upload body is cut at the progress timeout", func(t *testing.T) {
		body := bytes.Repeat([]byte("s"), 64<<10)
		req := s.sign(t, http.MethodPut, "/slowbucket/stalled", "", body)

		conn, err := net.Dial("tcp", s.host)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()

		var head bytes.Buffer
		fmt.Fprintf(&head, "PUT /slowbucket/stalled HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n", s.host, len(body))
		for _, name := range []string{"X-Amz-Date", "X-Amz-Content-Sha256"} {
			fmt.Fprintf(&head, "%s: %s\r\n", name, req.Header.Get(name))
		}
		fmt.Fprintf(&head, "Authorization: %s\r\n\r\n", s.authorization(http.MethodPut, "/slowbucket/stalled", "", req.Header))
		head.Write(body[:16<<10])

		if _, err := conn.Write(head.Bytes()); err != nil {
			t.Fatalf("write request head: %v", err)
		}

		start := time.Now()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		reply, _ := io.ReadAll(conn)
		elapsed := time.Since(start)

		if elapsed > 3*time.Second {
			t.Fatalf("stalled upload held for %v, want about %v", elapsed, timeouts.Progress)
		}
		if !bytes.Contains(reply, []byte("<Code>RequestTimeout</Code>")) {
			t.Fatalf("reply=%q, want RequestTimeout error", reply)
		}
	})

	t.Run("slow but progressing upload outlives both timeouts", func(t *testing.T) {
		body := bytes.Repeat([]byte("p"), 32<<10)
		req := s.sign(t, http.MethodPut, "/slowbucket/progressing", "", body)
		req.Body = io.NopCloser(&trickleReader{head: body[:16<<10], tail: body[16<<10:], step: 1 << 10, pause: 100 * time.Millisecond})
		req.ContentLength = int64(len(body))

		start := time.Now()
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatalf("slow upload: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("slow upload status=%d", resp.StatusCode)
		}
		if elapsed := time.Since(start); elapsed < timeouts.HeaderRead+timeouts.Progress {
			t.Fatalf("upload finished in %v, the test must outlast the timeouts", elapsed)
		}
	})
}

func TestS3PanicRecovered(t *testing.T) {
	testutil.SetupServer(t)

	app := NewRouter(func() time.Time { return testNow })
	app.Patch("/panicbucket", func(c *fiber.Ctx) error {
		panic("boom")
	})
	s := startListeningS3Server(t, app, ioutils.DefaultConnTimeouts)

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantCode   string
	}{
		{name: "panicking handler answers 500", method: http.MethodPatch, path: "/panicbucket", wantStatus: http.StatusInternalServerError, wantCode: "<Code>InternalError</Code>"},
		{name: "server keeps serving", method: http.MethodGet, path: "/", wantStatus: http.StatusOK, wantCode: "ListAllMyBucketsResult"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, tt.method, tt.path, "", nil)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tt.wantStatus || !strings.Contains(string(body), tt.wantCode) {
				t.Fatalf("status=%d body=%s, want %d with %s", resp.StatusCode, body, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

func TestS3LargeSignedHeaderSetAccepted(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "hdrbucket"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	tests := []struct {
		name     string
		metadata int
	}{
		{name: "two KiB of user metadata", metadata: 2 << 10},
		{name: "no user metadata", metadata: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte("large headers")
			req := s.sign(t, http.MethodPut, "/hdrbucket/obj", "", body)

			if tt.metadata > 0 {
				for i := 0; i < 16; i++ {
					req.Header.Set(fmt.Sprintf("X-Amz-Meta-Field%02d", i), strings.Repeat("m", tt.metadata/16-24))
				}
			}

			key := sha256.Sum256([]byte("customer key"))
			keyMD5 := hex.EncodeToString(key[:16])
			req.Header.Set("X-Amz-Tagging", strings.Repeat("t", 900)+"=v")
			req.Header.Set("X-Amz-Server-Side-Encryption-Customer-Algorithm", "AES256")
			req.Header.Set("X-Amz-Server-Side-Encryption-Customer-Key", strings.Repeat("k", 44))
			req.Header.Set("X-Amz-Server-Side-Encryption-Customer-Key-Md5", keyMD5)
			req.Header.Set("User-Agent", strings.Repeat("aws-sdk-go-v2/1.0 ", 40))

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			body, _ = io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode == http.StatusRequestHeaderFieldsTooLarge {
				t.Fatalf("large header set rejected with 431")
			}
			if !bytes.Contains(body, []byte("<Error>")) && resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
		})
	}
}
