package admin

import (
	"encoding/json"
	"errors"

	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

type encryptionRequest struct {
	Algorithm        string `json:"algorithm"`
	KMSKeyID         string `json:"kms_key_id,omitempty"`
	BucketKeyEnabled bool   `json:"bucket_key_enabled,omitempty"`
}

func PutBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}

	var req encryptionRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	cfg := &bucketService.EncryptionConfig{Algorithm: req.Algorithm, KMSKeyID: req.KMSKeyID, BucketKeyEnabled: req.BucketKeyEnabled}
	err := bucketService.PutEncryption(bucketName, cfg)
	recordAdmin(c, "encryption.set", "bucket", bucketName, err)

	if err != nil {
		return response.Error(c, fiber.StatusBadRequest, err.Error())
	}

	stored, err := bucketService.GetEncryption(bucketName)
	if err != nil {
		return response.InternalError(c, err)
	}
	return response.JSON(c, stored)
}

func GetBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	cfg, err := bucketService.GetEncryption(bucketName)
	if err != nil {
		if errors.Is(err, bucketService.ErrEncryptionNotFound) {
			return response.Error(c, fiber.StatusNotFound, err.Error())
		}
		return response.InternalError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeleteBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeleteEncryption(bucketName)
	recordAdmin(c, "encryption.delete", "bucket", bucketName, err)

	if err != nil {
		return response.InternalError(c, err)
	}
	return response.JSON(c, fiber.Map{"deleted": true})
}
