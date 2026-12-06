package s3

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/storage"
)

func TestObjectLookupErrorAnswers503WhenTooFewNodesAnswer(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "quorum not reached", err: fmt.Errorf("failed to get metadata: %w", storage.ErrDrivesUnavailable), want: fiber.StatusServiceUnavailable},
		{name: "object absent", err: storage.ErrMetadataNotFound, want: fiber.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				return writeObjectLookupError(c, tt.err, "object not found", "/b/k")
			})

			resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/", nil), -1)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			if resp.StatusCode != tt.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}
