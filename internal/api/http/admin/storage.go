package admin

import (
	"encoding/json"
	"path/filepath"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/storage"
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

type replaceDriveRequest struct {
	Path string `json:"path"`
}

func ReplaceStorageDrive(c *fiber.Ctx) error {
	var req replaceDriveRequest
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}
	if req.Path == "" || !filepath.IsAbs(req.Path) {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "path must be the absolute path of the drive on the server")
	}

	path := filepath.Clean(req.Path)
	drive, err := storage.ReplaceDrive(path)
	recordAdmin(c, "storage.drive.replace", "drive", path, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusAccepted)
	return response.JSON(c, drive)
}
