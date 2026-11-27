package validation

import (
	"strings"
	"unicode"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/api/objectkey"
	"github.com/gofiber/fiber/v2"
)

const MaxKeyBytes = 1024

func ValidateKey(c *fiber.Ctx) (string, error) {
	key, err := objectkey.FromPath(c.Path())
	if err != nil {
		return "", response.Error(c, fiber.StatusBadRequest, "Invalid key format")
	}

	if key == "" {
		return "", response.Error(c, fiber.StatusBadRequest, "Missing object key")
	}

	if len(key) > MaxKeyBytes {
		return "", response.Error(c, fiber.StatusBadRequest, "Key too long")
	}

	if strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return "", response.Error(c, fiber.StatusBadRequest, "Invalid key format")
	}

	if strings.Contains(key, "..") {
		return "", response.Error(c, fiber.StatusBadRequest, "Invalid key format")
	}

	return key, nil
}

func ValidateContentType(c *fiber.Ctx, allowedTypes ...string) error {
	contentType := c.Get("Content-Type")

	for _, allowed := range allowedTypes {
		if strings.Contains(contentType, allowed) {
			return nil
		}
	}

	return response.Error(c, fiber.StatusBadRequest, "Invalid content type")
}

func RejectMultipart(c *fiber.Ctx) error {
	ct := strings.ToLower(c.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		return response.Error(c, fiber.StatusBadRequest, "Invalid request")
	}
	return nil
}
