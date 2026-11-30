package response

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/cluster"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/lifecycle"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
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
		{name: "invalid bucket name surfaces", err: fmt.Errorf("%w: A", bucket.ErrInvalidBucketName), wantStatus: 400, wantBody: "invalid bucket name: A"},
		{name: "bucket exists is a conflict", err: fmt.Errorf("%w: b", bucket.ErrBucketExists), wantStatus: 409, wantBody: "bucket already exists: b"},
		{name: "bucket not empty is a conflict", err: fmt.Errorf("%w: b", bucket.ErrBucketNotEmpty), wantStatus: 409, wantBody: "bucket not empty: b"},
		{name: "bucket not found is not found", err: fmt.Errorf("%w: b", bucket.ErrBucketNotFound), wantStatus: 404, wantBody: "bucket not found: b"},
		{name: "s3 key not found is not found", err: auth.ErrS3KeyNotFound, wantStatus: 404, wantBody: "s3 key not found"},
		{name: "invalid argument surfaces", err: fmt.Errorf("%w: too many tags", bucket.ErrInvalidArgument), wantStatus: 400, wantBody: "too many tags"},
		{name: "lifecycle validation surfaces", err: fmt.Errorf("put lifecycle: %w", bucket.ValidateLifecycle(&bucket.LifecycleConfiguration{})), wantStatus: 400, wantBody: "at least one Rule required"},
		{name: "unavailable dependency hides the cause", err: fmt.Errorf("%w: dial tcp 10.0.0.5:8200: connection refused", sse.ErrKMSUnavailable), wantStatus: 503, wantBody: `"kms backend unavailable"`},
		{name: "target secret kms failure on a missing key is unavailable", err: fmt.Errorf("%w: open secret of target t1: %w", replication.ErrSecretKMS, sse.ErrKMSKeyNotFound), wantStatus: 503, wantBody: `"the KMS could not seal or open the target secret key"`},
		{name: "target secret kms failure on a disabled key is unavailable", err: fmt.Errorf("%w: open secret of target t1: %w", replication.ErrSecretKMS, sse.ErrKMSKeyDisabled), wantStatus: 503, wantBody: `"the KMS could not seal or open the target secret key"`},
		{name: "scheduled lifecycle pass is a conflict", err: lifecycle.ErrScheduledRunInProgress, wantStatus: 409, wantBody: "the scheduled lifecycle pass is running"},
		{name: "cluster stale layout is a conflict", err: cluster.ErrLayoutStale, wantStatus: 409, wantBody: "layout version stale"},
		{name: "wrapped cause is hidden", err: fmt.Errorf("store s3 key: %w", errors.New("pebble: disk")), wantStatus: 500, wantBody: InternalErrorMessage},
		{name: "unwrapped internal error is hidden", err: fmt.Errorf("database not initialized"), wantStatus: 500, wantBody: InternalErrorMessage},
		{name: "unknown plain error is hidden", err: errors.New("pebble: disk"), wantStatus: 500, wantBody: InternalErrorMessage},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
			app.Get("/", func(c *fiber.Ctx) error { return ServiceError(c, tt.err) })

			resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.wantStatus)
			}
			if !strings.Contains(string(body), tt.wantBody) || strings.Contains(string(body), "10.0.0.5") {
				t.Fatalf("body=%q want %q", body, tt.wantBody)
			}
			if tt.wantStatus == fiber.StatusInternalServerError && (strings.Contains(string(body), "pebble") || strings.Contains(string(body), "database")) {
				t.Fatalf("leaked cause: %s", body)
			}
		})
	}
}

func serveError(t *testing.T, handler fiber.Handler) (int, ErrorResponse) {
	t.Helper()

	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Get("/", handler)

	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	var body ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return resp.StatusCode, body
}

func TestEveryMappedSentinelAnswersWithItsCode(t *testing.T) {
	for _, mapping := range serviceErrors {
		t.Run(mapping.target.Error(), func(t *testing.T) {
			status, body := serveError(t, func(c *fiber.Ctx) error {
				return ServiceError(c, fmt.Errorf("handle request: %w", mapping.target))
			})

			if status != mapping.status || body.Code != mapping.code || body.Code == "" {
				t.Errorf("got %d %q, want %d %q", status, body.Code, mapping.status, mapping.code)
			}
		})
	}
}

func TestErrorCodes(t *testing.T) {
	tests := []struct {
		name     string
		handler  fiber.Handler
		wantCode Code
	}{
		{name: "missing bucket", handler: func(c *fiber.Ctx) error { return ServiceError(c, fmt.Errorf("%w: b", bucket.ErrBucketNotFound)) }, wantCode: CodeBucketNotFound},
		{name: "missing public access block", handler: func(c *fiber.Ctx) error { return ServiceError(c, bucket.ErrNoPublicAccessBlock) }, wantCode: CodeNoSuchPublicAccessBlock},
		{name: "missing bucket policy", handler: func(c *fiber.Ctx) error { return ServiceError(c, bucket.ErrNoBucketPolicy) }, wantCode: CodeNoSuchBucketPolicy},
		{name: "kms failure behind a missing key stays unavailable", handler: func(c *fiber.Ctx) error {
			return ServiceError(c, fmt.Errorf("%w: %w", replication.ErrSecretKMS, sse.ErrKMSKeyNotFound))
		}, wantCode: CodeKMSUnavailable},
		{name: "lifecycle validation", handler: func(c *fiber.Ctx) error {
			return ServiceError(c, bucket.ValidateLifecycle(&bucket.LifecycleConfiguration{}))
		}, wantCode: CodeInvalidArgument},
		{name: "unmapped error", handler: func(c *fiber.Ctx) error { return ServiceError(c, errors.New("pebble: disk")) }, wantCode: CodeInternalError},
		{name: "returned plain error", handler: func(c *fiber.Ctx) error { return errors.New("pebble: disk") }, wantCode: CodeInternalError},
		{name: "invalid body", handler: func(c *fiber.Ctx) error { return InvalidBody(c, "Invalid JSON body") }, wantCode: CodeInvalidRequestBody},
		{name: "fiber not found", handler: func(c *fiber.Ctx) error { return fiber.ErrNotFound }, wantCode: CodeNotFound},
		{name: "fiber body too large", handler: func(c *fiber.Ctx) error { return fiber.ErrRequestEntityTooLarge }, wantCode: CodeEntityTooLarge},
		{name: "unlisted client status", handler: func(c *fiber.Ctx) error { return fiber.ErrTeapot }, wantCode: CodeInvalidArgument},
		{name: "unlisted server status", handler: func(c *fiber.Ctx) error { return fiber.ErrGatewayTimeout }, wantCode: CodeInternalError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, body := serveError(t, tt.handler); body.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", body.Code, tt.wantCode)
			}
		})
	}
}
