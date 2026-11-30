package middleware

import (
	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/storage"
)

func TrackActivity() fiber.Handler {
	return func(c *fiber.Ctx) error {
		defer storage.BeginActivity()()
		return c.Next()
	}
}
