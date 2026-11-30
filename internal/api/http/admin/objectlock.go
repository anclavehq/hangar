package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
)

type objectLockRequest struct {
	Enabled          bool                            `json:"enabled"`
	DefaultRetention *bucketService.DefaultRetention `json:"default_retention,omitempty"`
}

func PutBucketObjectLock(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}

	var req objectLockRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	cfg := &bucketService.ObjectLockConfig{Enabled: req.Enabled, DefaultRetention: req.DefaultRetention}
	err := bucketService.PutObjectLockConfig(bucketName, cfg)
	recordAdmin(c, "objectlock.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func GetBucketObjectLock(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	cfg, err := bucketService.GetObjectLockConfig(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}
