package s3

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
)

func TestReplicationWriteErrorPrefersTheSecretFailure(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantStatus  int
		wantMessage string
	}{
		{
			name:        "kms failure wrapping a missing target",
			err:         fmt.Errorf("%w: open secret of target t1: %w", replication.ErrSecretKMS, bucket.ErrRemoteTargetNotFound),
			wantStatus:  http.StatusServiceUnavailable,
			wantMessage: "The KMS could not open the remote target secret; retry later",
		},
		{
			name:        "kms failure wrapping a missing kms key",
			err:         fmt.Errorf("%w: open secret of target t1: %w", replication.ErrSecretKMS, sse.ErrKMSKeyNotFound),
			wantStatus:  http.StatusServiceUnavailable,
			wantMessage: "The KMS could not open the remote target secret; retry later",
		},
		{
			name:        "missing master key",
			err:         fmt.Errorf("open target t1: %w", replication.ErrMasterKeyMissing),
			wantStatus:  http.StatusServiceUnavailable,
			wantMessage: "The master key is not configured: remote target secrets sealed with it cannot be read",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error { return replicationWriteError(c, "src", tt.err) })

			resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tt.wantStatus, body)
			}
			if !strings.Contains(string(body), tt.wantMessage) || strings.Contains(string(body), "t1") {
				t.Fatalf("body=%s want message %q without the cause", body, tt.wantMessage)
			}
		})
	}
}
