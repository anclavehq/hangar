package admin

import (
	"encoding/json"

	"github.com/anclavehq/hangar/internal/api/http/response"
	bucketService "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

func PutBucketTagging(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.InvalidBody(c, "Body required")
	}

	var tags []bucketService.Tag
	if err := json.Unmarshal(body, &tags); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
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
