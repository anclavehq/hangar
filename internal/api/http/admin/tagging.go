package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
)

func PutBucketTagging(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}

	var tags []bucketService.Tag
	if err := json.Unmarshal(body, &tags); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	err := bucketService.PutBucketTagging(bucketName, tags)
	recordAdmin(c, "tagging.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, tags)
}

func GetBucketTagging(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	tags, err := bucketService.GetBucketTagging(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, tags)
}

func DeleteBucketTagging(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeleteBucketTagging(bucketName)
	recordAdmin(c, "tagging.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"deleted": true})
}
