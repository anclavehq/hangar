package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/api/http/response"
	bucketService "github.com/anclavehq/hangar/internal/service/bucket"
)

type encryptionRequest struct {
	Algorithm        string `json:"algorithm"`
	KMSKeyID         string `json:"kms_key_id,omitempty"`
	BucketKeyEnabled bool   `json:"bucket_key_enabled,omitempty"`
}

type encryptionResponse struct {
	Algorithm        string `json:"algorithm"`
	KMSKeyID         string `json:"kms_key_id,omitempty"`
	BucketKeyEnabled bool   `json:"bucket_key_enabled"`
}

func newEncryptionResponse(cfg *bucketService.EncryptionConfig) encryptionResponse {
	return encryptionResponse{Algorithm: cfg.Algorithm, KMSKeyID: cfg.KMSKeyID, BucketKeyEnabled: cfg.BucketKeyEnabled}
}

func PutBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.InvalidBody(c, "Body required")
	}

	var req encryptionRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}

	cfg := &bucketService.EncryptionConfig{Algorithm: req.Algorithm, KMSKeyID: req.KMSKeyID, BucketKeyEnabled: req.BucketKeyEnabled}
	err := bucketService.PutEncryption(bucketName, cfg)
	recordAdmin(c, "encryption.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	stored, err := bucketService.GetEncryption(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, newEncryptionResponse(stored))
}

func GetBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	cfg, err := bucketService.GetEncryption(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, newEncryptionResponse(cfg))
}

func DeleteBucketEncryption(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeleteEncryption(bucketName)
	recordAdmin(c, "encryption.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"deleted": true})
}
