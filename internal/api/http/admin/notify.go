package admin

import (
	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/notify"
)

func NotifyStatus(c *fiber.Ctx) error {
	svc := notify.Active()
	if svc == nil {
		return response.JSON(c, fiber.Map{"targets": []notify.TargetStatus{}})
	}

	statuses, err := svc.Status()
	if err != nil {
		return response.InternalError(c, err)
	}
	return response.JSON(c, fiber.Map{"targets": statuses})
}
