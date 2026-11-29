package admin

import (
	"encoding/json"
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/policy"
)

func PutBucketPolicy(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.PutPolicy(bucketName, c.Body())
	recordAdmin(c, "policy.set", "bucket", bucketName, err)

	switch {
	case err == nil:
		return c.SendStatus(fiber.StatusNoContent)
	case errors.Is(err, policy.ErrMalformedPolicy), errors.Is(err, policy.ErrPolicyTooLarge):
		return response.Error(c, fiber.StatusBadRequest, err.Error())
	case errors.Is(err, bucketService.ErrPublicPolicyBlocked):
		return response.Error(c, fiber.StatusForbidden, err.Error())
	case errors.Is(err, bucketService.ErrBucketNotFound):
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	return response.InternalError(c, err)
}

func GetBucketPolicy(c *fiber.Ctx) error {
	raw, _, err := bucketService.GetPolicy(c.Params("bucket"))
	if errors.Is(err, bucketService.ErrNoBucketPolicy) {
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	if err != nil {
		return response.InternalError(c, err)
	}

	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Send(raw)
}

func DeleteBucketPolicy(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeletePolicy(bucketName)
	recordAdmin(c, "policy.delete", "bucket", bucketName, err)

	if errors.Is(err, bucketService.ErrBucketNotFound) {
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	if err != nil {
		return response.InternalError(c, err)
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

	if errors.Is(err, bucketService.ErrBucketNotFound) {
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	if err != nil {
		return response.InternalError(c, err)
	}
	return response.JSON(c, cfg)
}

func GetPublicAccessBlock(c *fiber.Ctx) error {
	cfg, err := bucketService.GetPublicAccessBlock(c.Params("bucket"))
	if errors.Is(err, bucketService.ErrNoPublicAccessBlock) || errors.Is(err, bucketService.ErrBucketNotFound) {
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	if err != nil {
		return response.InternalError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeletePublicAccessBlock(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeletePublicAccessBlock(bucketName)
	recordAdmin(c, "public_access_block.delete", "bucket", bucketName, err)

	if errors.Is(err, bucketService.ErrBucketNotFound) {
		return response.Error(c, fiber.StatusNotFound, err.Error())
	}
	if err != nil {
		return response.InternalError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
