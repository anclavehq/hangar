package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/config"
)

type fakeClock struct{ now time.Time }

func (f *fakeClock) Now() time.Time { return f.now }

func newThrottledAdminApp(t *testing.T, clock *fakeClock) *fiber.App {
	t.Helper()
	config.SetAdminTokenForTest("s3cr3t")
	t.Cleanup(func() { config.SetAdminTokenForTest("") })

	auth := &AdminAuth{failures: newAuthFailureLimiter(clock.Now)}
	app := fiber.New(fiber.Config{ErrorHandler: response.ErrorHandler})
	app.Get("/admin/ping", auth.Require(), func(c *fiber.Ctx) error {
		return c.SendStatus(fiber.StatusOK)
	})
	return app
}

func adminPing(t *testing.T, app *fiber.App, header string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/admin/ping", nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	return resp
}

func TestAdminAuthFailuresAreThrottled(t *testing.T) {
	tests := []struct {
		name       string
		failures   int
		elapsed    time.Duration
		header     string
		wantStatus int
	}{
		{name: "below the limit a wrong token is unauthorized", failures: adminAuthMaxFailures - 1, header: "Bearer nope", wantStatus: http.StatusUnauthorized},
		{name: "past the limit a wrong token is throttled", failures: adminAuthMaxFailures, header: "Bearer nope", wantStatus: http.StatusTooManyRequests},
		{name: "past the limit the right token is throttled too", failures: adminAuthMaxFailures, header: "Bearer s3cr3t", wantStatus: http.StatusTooManyRequests},
		{name: "just before the window ends the wait is still announced", failures: adminAuthMaxFailures, elapsed: adminAuthFailureWindow - 300*time.Millisecond, header: "Bearer s3cr3t", wantStatus: http.StatusTooManyRequests},
		{name: "after the window the right token is accepted", failures: adminAuthMaxFailures, elapsed: adminAuthFailureWindow, header: "Bearer s3cr3t", wantStatus: http.StatusOK},
		{name: "requests without credentials are never counted", failures: 0, header: "", wantStatus: http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
			app := newThrottledAdminApp(t, clock)

			for range tt.failures {
				if resp := adminPing(t, app, "Bearer nope"); resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("seeding failure status=%d want 401", resp.StatusCode)
				}
			}
			clock.now = clock.now.Add(tt.elapsed)

			resp := adminPing(t, app, tt.header)
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d", resp.StatusCode, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusTooManyRequests {
				retry, err := strconv.Atoi(resp.Header.Get(fiber.HeaderRetryAfter))
				if err != nil || retry <= 0 || retry > int(adminAuthFailureWindow.Seconds()) {
					t.Fatalf("Retry-After=%q want 1..%d seconds", resp.Header.Get(fiber.HeaderRetryAfter), int(adminAuthFailureWindow.Seconds()))
				}
			}
		})
	}
}

func TestAdminAuthSuccessesDoNotConsumeTheBudget(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	app := newThrottledAdminApp(t, clock)

	for i := range 3 * adminAuthMaxFailures {
		if resp := adminPing(t, app, "Bearer s3cr3t"); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d want 200", i, resp.StatusCode)
		}
	}
}

func TestAuthFailureLimiterStaysBounded(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	limiter := newAuthFailureLimiter(clock.Now)

	for i := range 3 * adminAuthTrackedClients {
		clock.now = clock.now.Add(time.Millisecond)
		limiter.recordFailure(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}

	if n := len(limiter.clients); n > adminAuthTrackedClients {
		t.Fatalf("limiter tracks %d clients, want at most %d", n, adminAuthTrackedClients)
	}

	for range adminAuthMaxFailures {
		limiter.recordFailure("192.0.2.1")
	}
	if limiter.blockedFor("192.0.2.1") <= 0 {
		t.Fatal("a client over the limit is not blocked once the table is full")
	}
}
