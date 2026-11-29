package middleware

import (
	"strings"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

var authRequiredQueryParams = []string{"versions", "versionId", "uploadId"}

func isAnonymousReadAllowed(c *fiber.Ctx) bool {
	if c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead {
		return false
	}

	args := c.Request().URI().QueryArgs()
	for _, param := range authRequiredQueryParams {
		if args.Has(param) {
			return false
		}
	}

	return true
}

func RequireAuth(perm string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		bucketName := c.Params("bucket")
		if bucketName != "" {
			info, err := bucket.GetBucket(bucketName)
			if err == nil && info.PubliclyReadable() && isAnonymousReadAllowed(c) {
				return c.Next()
			}
		}

		authHeader := c.Get("Authorization")
		if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
			return response.Error(c, fiber.StatusUnauthorized, "Missing or invalid Authorization header")
		}
		raw := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if raw == "" {
			return response.Error(c, fiber.StatusUnauthorized, "Empty bearer token")
		}

		tok, err := auth.VerifyToken(raw, bucketName, perm)
		if err != nil {
			return response.Error(c, fiber.StatusUnauthorized, "Unauthorized")
		}
		c.Locals("auth_token", tok)
		return c.Next()
	}
}
