package response

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
)

func TestErrorHandlerDoesNotLeakInternalErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
	}{
		{name: "plain error is generic", err: errors.New("open /secret/path: permission denied"), wantStatus: 500, wantBody: InternalErrorMessage},
		{name: "fiber error keeps message", err: fiber.NewError(413, "Request Entity Too Large"), wantStatus: 413, wantBody: "Request Entity Too Large"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
			app.Get("/", func(c *fiber.Ctx) error { return tt.err })

			resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.wantStatus)
			}
			if !strings.Contains(string(body), tt.wantBody) || strings.Contains(string(body), "/secret") {
				t.Fatalf("body=%q want %q without internals", body, tt.wantBody)
			}
		})
	}
}

func TestServiceError(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
	}{
		{name: "invalid permission surfaces", err: fmt.Errorf("%w: x", auth.ErrInvalidPermission), wantStatus: 400, wantBody: "invalid permission: x"},
		{name: "missing permissions surfaces", err: auth.ErrPermissionRequired, wantStatus: 400, wantBody: "at least one permission required"},
		{name: "missing bucket surfaces", err: auth.ErrBucketRequired, wantStatus: 400, wantBody: "bucket required"},
		{name: "invalid bucket name surfaces", err: fmt.Errorf("%w: A", bucket.ErrInvalidBucketName), wantStatus: 400, wantBody: "invalid bucket name: A"},
		{name: "bucket exists surfaces", err: fmt.Errorf("%w: b", bucket.ErrBucketExists), wantStatus: 400, wantBody: "bucket already exists: b"},
		{name: "bucket not empty surfaces", err: fmt.Errorf("%w: b", bucket.ErrBucketNotEmpty), wantStatus: 400, wantBody: "bucket not empty: b"},
		{name: "wrapped cause is hidden", err: fmt.Errorf("store token: %w", errors.New("pebble: disk")), wantStatus: 500, wantBody: InternalErrorMessage},
		{name: "unwrapped internal error is hidden", err: fmt.Errorf("database not initialized"), wantStatus: 500, wantBody: InternalErrorMessage},
		{name: "unknown plain error is hidden", err: errors.New("pebble: disk"), wantStatus: 500, wantBody: InternalErrorMessage},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
			app.Get("/", func(c *fiber.Ctx) error { return ServiceError(c, tt.err, "test") })

			resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.wantStatus)
			}
			if !strings.Contains(string(body), tt.wantBody) {
				t.Fatalf("body=%q want %q", body, tt.wantBody)
			}
			if tt.wantStatus == fiber.StatusInternalServerError && (strings.Contains(string(body), "pebble") || strings.Contains(string(body), "database")) {
				t.Fatalf("leaked cause: %s", body)
			}
		})
	}
}
