package s3

import (
	"bytes"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/testutil"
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
