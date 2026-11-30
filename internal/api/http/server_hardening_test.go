package http

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/ioutils"
)

func startListeningServer(t *testing.T, app *fiber.App, timeouts ioutils.ConnTimeouts) string {
	t.Helper()

	reserve, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := reserve.Addr().String()
	_ = reserve.Close()

	serveErr := make(chan error, 1)
	go func() { serveErr <- listenWithTimeouts(app, addr, timeouts) }()
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(time.Second)
		<-serveErr
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
			return addr
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server on %s never started listening", addr)
	return ""
}

func TestHTTPRecoversFromPanics(t *testing.T) {
	testutil.SetupServer(t)

	app := Router()
	app.Patch("/panic", func(c *fiber.Ctx) error {
		panic("boom")
	})
	addr := startListeningServer(t, app, ioutils.DefaultConnTimeouts)
	client := &http.Client{Timeout: 5 * time.Second}

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantBody   string
	}{
		{name: "panicking handler answers 500", method: http.MethodPatch, path: "/panic", wantStatus: http.StatusInternalServerError, wantBody: response.InternalErrorMessage},
		{name: "server keeps serving", method: http.MethodGet, path: "/healthz", wantStatus: http.StatusOK, wantBody: "ok"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, "http://"+addr+tt.path, nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != tt.wantStatus || !strings.Contains(string(body), tt.wantBody) {
				t.Fatalf("status=%d body=%s, want %d with %q", resp.StatusCode, body, tt.wantStatus, tt.wantBody)
			}
		})
	}
}

func TestHTTPConnectionDeadlines(t *testing.T) {
	testutil.SetupServer(t)

	timeouts := ioutils.ConnTimeouts{Progress: 300 * time.Millisecond, HeaderRead: 500 * time.Millisecond}
	addr := startListeningServer(t, Router(), timeouts)

	tests := []struct {
		name  string
		start string
	}{
		{name: "never completed request line", start: "GET /heal"},
		{name: "headers trickled byte by byte", start: "GET /healthz HTTP/1.1\r\nHost: x\r\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()

			closed := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				close(closed)
			}()

			start := time.Now()
			fmt.Fprint(conn, tt.start)
			for i := 0; i < 40; i++ {
				select {
				case <-closed:
					if elapsed := time.Since(start); elapsed > 2*time.Second {
						t.Fatalf("connection closed after %v, want about %v", elapsed, timeouts.HeaderRead)
					}
					return
				case <-time.After(100 * time.Millisecond):
				}
				_, _ = conn.Write([]byte("X"))
			}
			t.Fatalf("slow client still connected after %v", time.Since(start))
		})
	}
}

func TestHTTPLargeRequestHeadAccepted(t *testing.T) {
	s := newTestServer(t)

	tests := []struct {
		name    string
		headers int
	}{
		{name: "twelve KiB of headers", headers: 48},
		{name: "few headers", headers: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, s.url+"/healthz", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			for i := 0; i < tt.headers; i++ {
				req.Header.Set(fmt.Sprintf("X-Extra-%02d", i), strings.Repeat("v", 240))
			}

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d, want 200", resp.StatusCode)
			}
		})
	}
}
