package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
)

type versioningRequest struct {
	Enabled bool `json:"enabled"`
}

func UpdateVersioning(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var req versioningRequest
	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	info, err := bucketService.UpdateVersioning(bucketName, req.Enabled)

	recordAdmin(c, "bucket.versioning", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	return response.JSON(c, info)
}
