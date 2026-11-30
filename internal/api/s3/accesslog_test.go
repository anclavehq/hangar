package s3

import (
	"bytes"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/testutil"
)

func TestAccessLogKeepsResponseStreamed(t *testing.T) {
	testutil.SetupServer(t)

	tests := []struct {
		name   string
		size   int
		length int
	}{
		{name: "sized stream", size: 1 << 20, length: 1 << 20},
		{name: "unsized stream", size: 64 << 10, length: -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.Repeat([]byte("s"), tc.size)
			var streamedAfterLog bool

			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				err := c.Next()
				streamedAfterLog = c.Response().IsBodyStream()
				return err
			})
			app.Use(accessLogMiddleware)
			app.Get("/:bucket/*", func(c *fiber.Ctx) error {
				c.Response().SetBodyStream(bytes.NewReader(body), tc.length)
				return nil
			})

			resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/logbucket/key", nil), -1)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			defer resp.Body.Close()

			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if !bytes.Equal(got, body) {
				t.Fatalf("body has %d bytes, want %d", len(got), len(body))
			}
			if !streamedAfterLog {
				t.Fatalf("access log middleware buffered the streamed response body")
			}
		})
	}
}

func TestLoggedObjectSize(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		body    string
		respond func(c *fiber.Ctx) error
		want    int64
	}{
		{
			name:    "full get reports the object length",
			method:  fiber.MethodGet,
			path:    "/logbucket/key",
			respond: func(c *fiber.Ctx) error { return c.Send(bytes.Repeat([]byte("g"), 120)) },
			want:    120,
		},
		{
			name:   "range get reports the whole object size",
			method: fiber.MethodGet,
			path:   "/logbucket/key",
			respond: func(c *fiber.Ctx) error {
				c.Set(fiber.HeaderContentRange, "bytes 0-9/1000")
				return c.Status(fiber.StatusPartialContent).Send(bytes.Repeat([]byte("r"), 10))
			},
			want: 1000,
		},
		{
			name:    "put reports the uploaded length",
			method:  fiber.MethodPut,
			path:    "/logbucket/key",
			body:    "uploaded body",
			respond: func(c *fiber.Ctx) error { return nil },
			want:    13,
		},
		{
			name:    "aws-chunked put reports the decoded length",
			method:  fiber.MethodPut,
			path:    "/logbucket/key",
			headers: map[string]string{"x-amz-decoded-content-length": "7"},
			body:    "chunk-signed payload",
			respond: func(c *fiber.Ctx) error { return nil },
			want:    7,
		},
		{
			name:    "bucket request has no object size",
			method:  fiber.MethodGet,
			path:    "/logbucket",
			respond: func(c *fiber.Ctx) error { return c.SendString("listing") },
			want:    0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got int64

			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				err := c.Next()
				got = loggedObjectSize(c)
				return err
			})
			app.Use(objectKeyMiddleware)
			app.All("/:bucket/*", tc.respond)
			app.All("/:bucket", tc.respond)

			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(tc.body)))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}

			resp, err := app.Test(req, -1)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			resp.Body.Close()

			if got != tc.want {
				t.Fatalf("object size=%d want %d", got, tc.want)
			}
		})
	}
}
