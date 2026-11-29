package s3

import "github.com/gofiber/fiber/v2"

func sendEmptyOK(c *fiber.Ctx) error {
	c.Status(fiber.StatusOK)
	return nil
}
