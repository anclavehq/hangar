package admin

import (
	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/notify"
)

func NotifyStatus(c *fiber.Ctx) error {
	svc := notify.Active()
	if svc == nil {
		return response.JSON(c, fiber.Map{"targets": []notify.TargetStatus{}})
	}

	statuses, err := svc.Status()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"targets": statuses})
}
