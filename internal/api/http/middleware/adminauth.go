package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/gofiber/fiber/v2"
)

type adminCheck int

const (
	adminGranted adminCheck = iota
	adminDisabled
	adminMissingCredentials
	adminMalformedCredentials
	adminDenied
	adminThrottled
)

type AdminAuth struct {
	failures *authFailureLimiter
}

func NewAdminAuth() *AdminAuth {
	return &AdminAuth{failures: newAuthFailureLimiter(time.Now)}
}

func (a *AdminAuth) Require() fiber.Handler {
	return func(c *fiber.Ctx) error {
		switch check, retryAfter := a.check(c); check {
		case adminGranted:
			return c.Next()
		case adminDisabled:
			return response.Error(c, fiber.StatusServiceUnavailable, response.CodeAdminAPIDisabled, "Admin API disabled: no admin token configured")
		case adminMissingCredentials, adminMalformedCredentials:
			return response.Error(c, fiber.StatusUnauthorized, response.CodeUnauthorized, "Missing or invalid Authorization header")
		case adminThrottled:
			c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
			return response.Error(c, fiber.StatusTooManyRequests, response.CodeTooManyRequests, "Too many failed authentication attempts")
		default:
			return response.Error(c, fiber.StatusUnauthorized, response.CodeUnauthorized, "Unauthorized")
		}
	}
}

// Granted reports whether the request carries the admin token, without counting a wrong token
// as a failed attempt.
func (a *AdminAuth) Granted(c *fiber.Ctx) bool {
	return verifyAdmin(c) == adminGranted
}

func (a *AdminAuth) check(c *fiber.Ctx) (adminCheck, time.Duration) {
	result := verifyAdmin(c)
	if result != adminDenied && result != adminMalformedCredentials {
		return result, 0
	}

	ip := clientip.Of(c)
	if retryAfter := a.failures.blockedFor(ip); retryAfter > 0 {
		return adminThrottled, retryAfter
	}

	a.failures.recordFailure(ip)
	return result, 0
}

func verifyAdmin(c *fiber.Ctx) adminCheck {
	token := config.AdminToken()
	if token == "" {
		if config.AllowUnauthenticatedAdmin() {
			return adminGranted
		}
		return adminDisabled
	}

	authHeader := c.Get(fiber.HeaderAuthorization)
	if authHeader == "" {
		return adminMissingCredentials
	}

	raw, isBearer := strings.CutPrefix(authHeader, "Bearer ")
	switch {
	case !isBearer:
		return adminMalformedCredentials
	case tokensEqual(strings.TrimSpace(raw), token):
		return adminGranted
	default:
		return adminDenied
	}
}

func tokensEqual(got, want string) bool {
	gotDigest := sha256.Sum256([]byte(got))
	wantDigest := sha256.Sum256([]byte(want))

	return subtle.ConstantTimeCompare(gotDigest[:], wantDigest[:]) == 1
}
