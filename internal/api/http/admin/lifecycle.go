package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/lifecycle"
)

func StartLifecycleRun(c *fiber.Ctx) error {
	status, err := lifecycle.StartRun()
	recordAdmin(c, "lifecycle.run", "system", "", err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusAccepted)
	return response.JSON(c, status)
}

func GetLifecycleRun(c *fiber.Ctx) error {
	status, err := lifecycle.CurrentRun()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, status)
}

func PutBucketLifecycleAdmin(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}

	var cfg bucketService.LifecycleConfiguration
	if err := json.Unmarshal(body, &cfg); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	err := bucketService.PutLifecycle(bucketName, &cfg)
	recordAdmin(c, "lifecycle.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, &cfg)
}

func GetBucketLifecycleAdmin(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	cfg, err := bucketService.GetLifecycle(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeleteBucketLifecycleAdmin(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeleteLifecycle(bucketName)
	recordAdmin(c, "lifecycle.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"deleted": true})
}
