package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/gofiber/fiber/v2"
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
		{name: "past the limit the right token is still accepted", failures: adminAuthMaxFailures, header: "Bearer s3cr3t", wantStatus: http.StatusOK},
		{name: "past the limit a malformed header is throttled", failures: adminAuthMaxFailures, header: "Basic nope", wantStatus: http.StatusTooManyRequests},
		{name: "just before the window ends the wait is still announced", failures: adminAuthMaxFailures, elapsed: adminAuthFailureWindow - 300*time.Millisecond, header: "Bearer nope", wantStatus: http.StatusTooManyRequests},
		{name: "after the window a wrong token is unauthorized again", failures: adminAuthMaxFailures, elapsed: adminAuthFailureWindow, header: "Bearer nope", wantStatus: http.StatusUnauthorized},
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

func newProxiedAdminApp(t *testing.T, trusted []netip.Prefix) *fiber.App {
	t.Helper()
	config.SetAdminTokenForTest("s3cr3t")
	config.SetTrustedProxiesForTest(trusted)
	t.Cleanup(func() {
		config.SetAdminTokenForTest("")
		config.SetTrustedProxiesForTest(nil)
	})

	auth := &AdminAuth{failures: newAuthFailureLimiter(time.Now)}
	fiberConfig := fiber.Config{ErrorHandler: response.ErrorHandler}
	clientip.Configure(&fiberConfig)

	app := fiber.New(fiberConfig)
	app.Use(clientip.Middleware())
	app.Get("/admin/ping", auth.Require(), func(c *fiber.Ctx) error {
		return c.SendStatus(fiber.StatusOK)
	})
	return app
}

func adminPingFrom(t *testing.T, app *fiber.App, forwardedFor, header string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/admin/ping", nil)
	req.Header.Set("Authorization", header)
	req.Header.Set(fiber.HeaderXForwardedFor, forwardedFor)

	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestAdminAuthThrottlesTheForwardedClient(t *testing.T) {
	appTestPeer := netip.MustParsePrefix("0.0.0.0/32")

	tests := []struct {
		name       string
		trusted    []netip.Prefix
		wantStatus int
	}{
		{name: "a spoofed X-Forwarded-For from an untrusted peer is ignored", trusted: nil, wantStatus: http.StatusTooManyRequests},
		{name: "X-Forwarded-For from a trusted peer names the client", trusted: []netip.Prefix{appTestPeer}, wantStatus: http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := newProxiedAdminApp(t, tt.trusted)

			for range adminAuthMaxFailures {
				adminPingFrom(t, app, "203.0.113.7", "Bearer nope")
			}

			if got := adminPingFrom(t, app, "198.51.100.1", "Bearer nope"); got != tt.wantStatus {
				t.Fatalf("other client status=%d want=%d", got, tt.wantStatus)
			}
		})
	}
}
