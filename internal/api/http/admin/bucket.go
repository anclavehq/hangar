package admin

import (
	"encoding/json"

	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/replication"
	"github.com/gofiber/fiber/v2"
)

func ListBuckets(c *fiber.Ctx) error {
	buckets, err := bucketService.ListBuckets()
	if err != nil {
		return response.InternalError(c, err)
	}

	return c.JSON(buckets)
}

func CreateBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	req := &bucketService.CreateBucketRequest{
		Name: bucketName,
	}

	if body := c.Body(); len(body) > 0 {
		var opts publicRequest
		if err := json.Unmarshal(body, &opts); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"error": "invalid JSON body",
			})
		}
		req.Public = opts.Public
	}

	created, err := bucketService.CreateBucket(req)

	recordAdmin(c, "bucket.create", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err, "Failed to create bucket")
	}

	return c.Status(fiber.StatusCreated).JSON(created)
}

func GetBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	bucketInfo, err := bucketService.GetBucket(bucketName)
	if err != nil {
		return response.Error(c, fiber.StatusNotFound, "Bucket not found: "+bucketName)
	}

	return c.JSON(bucketInfo)
}

func DeleteBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	req := &bucketService.DeleteBucketRequest{
		Name:  bucketName,
		Force: c.QueryBool("force"),
	}

	err := bucketService.DeleteBucket(req)

	recordAdmin(c, "bucket.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err, "Failed to delete bucket")
	}
	if err := replication.BucketDeleted(bucketName); err != nil {
		return response.InternalError(c, err)
	}

	return c.JSON(fiber.Map{
		"bucket": bucketName,
		"status": "deleted",
	})
}
