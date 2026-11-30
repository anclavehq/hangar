package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/clientip"
	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/config"
)

type adminCheck int

const (
	adminGranted adminCheck = iota
	adminDisabled
	adminMissingCredentials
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
			return response.Error(c, fiber.StatusServiceUnavailable, "Admin API disabled: no admin token configured")
		case adminMissingCredentials:
			return response.Error(c, fiber.StatusUnauthorized, "Missing or invalid Authorization header")
		case adminThrottled:
			c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
			return response.Error(c, fiber.StatusTooManyRequests, "Too many failed authentication attempts")
		default:
			return response.Error(c, fiber.StatusUnauthorized, "Unauthorized")
		}
	}
}

func (a *AdminAuth) Granted(c *fiber.Ctx) bool {
	check, _ := a.check(c)
	return check == adminGranted
}

func (a *AdminAuth) check(c *fiber.Ctx) (adminCheck, time.Duration) {
	token := config.AdminToken()
	if token == "" {
		if config.AllowUnauthenticatedAdmin() {
			return adminGranted, 0
		}
		return adminDisabled, 0
	}

	authHeader := c.Get(fiber.HeaderAuthorization)
	if authHeader == "" {
		return adminMissingCredentials, 0
	}

	raw, isBearer := strings.CutPrefix(authHeader, "Bearer ")
	if isBearer && tokensEqual(strings.TrimSpace(raw), token) {
		return adminGranted, 0
	}

	ip := clientip.Of(c)
	if retryAfter := a.failures.blockedFor(ip); retryAfter > 0 {
		return adminThrottled, retryAfter
	}

	a.failures.recordFailure(ip)
	if !isBearer {
		return adminMissingCredentials, 0
	}
	return adminDenied, 0
}

func tokensEqual(got, want string) bool {
	gotDigest := sha256.Sum256([]byte(got))
	wantDigest := sha256.Sum256([]byte(want))

	return subtle.ConstantTimeCompare(gotDigest[:], wantDigest[:]) == 1
}
