package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
)

type websiteRequest struct {
	IndexDocument string `json:"index_document"`
	ErrorDocument string `json:"error_document,omitempty"`
}

func PutBucketWebsite(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	body := c.Body()
	if len(body) == 0 {
		return response.Error(c, fiber.StatusBadRequest, "Body required")
	}

	var req websiteRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	cfg := &bucketService.WebsiteConfig{IndexDocument: req.IndexDocument, ErrorDocument: req.ErrorDocument}
	if existing, getErr := bucketService.GetWebsite(bucketName); getErr == nil {
		cfg.RoutingRules = existing.RoutingRules
	}

	err := bucketService.PutWebsite(bucketName, cfg)
	recordAdmin(c, "website.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func GetBucketWebsite(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	cfg, err := bucketService.GetWebsite(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeleteBucketWebsite(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := bucketService.DeleteWebsite(bucketName)
	recordAdmin(c, "website.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"deleted": true})
}
