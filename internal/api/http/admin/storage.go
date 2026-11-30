package admin

import (
	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/storage"
)

func StorageStatus(c *fiber.Ctx) error {
	return response.JSON(c, storage.CurrentStorage())
}

func StartStorageHeal(c *fiber.Ctx) error {
	status, err := storage.RequestFullHeal()
	recordAdmin(c, "storage.heal", "system", "", err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusAccepted)
	return response.JSON(c, status)
}

func GetStorageHeal(c *fiber.Ctx) error {
	status, err := storage.CurrentHeal()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, status)
}
