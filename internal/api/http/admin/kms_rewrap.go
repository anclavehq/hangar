package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/object"
)

type startRewrapRequest struct {
	Bucket string `json:"bucket"`
}

func StartKMSRewrap(c *fiber.Ctx) error {
	var req startRewrapRequest
	if body := c.Body(); len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
		}
	}

	status, err := object.StartKMSRewrap(c.UserContext(), req.Bucket)
	recordAdmin(c, "kms.rewrap", "bucket", req.Bucket, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusAccepted)
	return response.JSON(c, status)
}

func GetKMSRewrap(c *fiber.Ctx) error {
	status, err := object.KMSRewrapStatus()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, status)
}
