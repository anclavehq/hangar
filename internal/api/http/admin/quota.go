package admin

import (
	"encoding/json"

	"github.com/anclavehq/hangar/internal/api/http/response"
	bucketService "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

type quotaRequest struct {
	MaxBytes   int64 `json:"max_bytes"`
	MaxObjects int64 `json:"max_objects"`
}

func UpdateQuota(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var req quotaRequest
	body := c.Body()
	if len(body) == 0 {
		return response.InvalidBody(c, "Body required")
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}

	info, err := bucketService.UpdateQuota(bucketName, req.MaxBytes, req.MaxObjects)

	recordAdmin(c, "bucket.quota", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	return response.JSON(c, newBucketResponse(info))
}
