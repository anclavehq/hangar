package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
)

func PutBucketPolicy(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.PutPolicy(bucketName, c.Body())
	recordAdmin(c, "policy.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func GetBucketPolicy(c *fiber.Ctx) error {
	raw, _, err := bucketService.GetPolicy(c.Params("bucket"))
	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Send(raw)
}

func DeleteBucketPolicy(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeletePolicy(bucketName)
	recordAdmin(c, "policy.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func PutPublicAccessBlock(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var cfg bucketService.PublicAccessBlock
	if err := json.Unmarshal(c.Body(), &cfg); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	err := bucketService.PutPublicAccessBlock(bucketName, cfg)
	recordAdmin(c, "public_access_block.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func GetPublicAccessBlock(c *fiber.Ctx) error {
	cfg, err := bucketService.GetPublicAccessBlock(c.Params("bucket"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeletePublicAccessBlock(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeletePublicAccessBlock(bucketName)
	recordAdmin(c, "public_access_block.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
