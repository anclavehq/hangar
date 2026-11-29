package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/object"
)

// ListObjects handles GET /buckets/:bucket/objects requests to list stored objects
func ListObjects(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	if _, err := bucket.GetBucket(bucketName); err != nil {
		return response.Error(c, fiber.StatusNotFound, "Bucket not found: "+bucketName)
	}

	result, err := object.ListObjectsInBucket(c.Context(), object.ListObjectsRequest{
		Bucket:            bucketName,
		Prefix:            c.Query("prefix"),
		MaxKeys:           c.QueryInt("max_keys"),
		ContinuationToken: c.Query("continuation_token"),
	})
	if errors.Is(err, object.ErrInvalidContinuationToken) {
		return response.Error(c, fiber.StatusBadRequest, "Invalid continuation_token")
	}
	if err != nil {
		return response.ErrorWithLog(c, fiber.StatusInternalServerError, "Internal server error", err, "Failed to list objects")
	}

	return response.JSON(c, result)
}
