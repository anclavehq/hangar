package admin

import (
	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/gofiber/fiber/v2"
)

func ListSSEKeys(c *fiber.Ctx) error {
	defaultKey, err := sse.KeyStatus(c.UserContext(), sse.DefaultKeyID())
	if err != nil {
		return response.ServiceError(c, err)
	}

	legacy, err := sse.List()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"default_key": defaultKey, "keys": legacy})
}

func RotateSSEKey(c *fiber.Ctx) error {
	id := sse.DefaultKeyID()
	key, err := sse.RotateKey(c.UserContext(), id)

	recordAdmin(c, "sse.rotate", "kms_key", id, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"active_key_id": key.ID, "latest_version": key.LatestVersion})
}
