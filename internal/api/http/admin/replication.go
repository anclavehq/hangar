package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/api/http/response"
	bucketService "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/replication"
)

func AddRemoteTarget(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var in replication.TargetInput
	if err := json.Unmarshal(c.Body(), &in); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	target, err := replication.AddTarget(c.UserContext(), bucketName, in)
	recordAdmin(c, "replication.target.add", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, target)
}

func ListRemoteTargets(c *fiber.Ctx) error {
	targets, err := replication.ListTargets(c.Params("bucket"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"targets": targets})
}

func RemoveRemoteTarget(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")
	id := c.Params("id")

	err := replication.RemoveTarget(bucketName, id)
	recordAdmin(c, "replication.target.remove", "bucket", bucketName+"/"+id, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func PutBucketReplication(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var cfg bucketService.ReplicationConfiguration
	if err := json.Unmarshal(c.Body(), &cfg); err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
	}

	err := replication.Configure(c.UserContext(), bucketName, cfg)
	recordAdmin(c, "replication.set", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func GetBucketReplication(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")
	if _, err := bucketService.GetBucket(bucketName); err != nil {
		return response.ServiceError(c, err)
	}

	cfg, err := bucketService.GetReplication(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, cfg)
}

func DeleteBucketReplication(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	err := replication.Unconfigure(bucketName)
	recordAdmin(c, "replication.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

type resyncRequest struct {
	Target string `json:"target"`
}

func ResyncBucketReplication(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	var req resyncRequest
	if body := c.Body(); len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
		}
	}

	err := replication.Resync(bucketName, req.Target)
	recordAdmin(c, "replication.resync", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	c.Status(fiber.StatusAccepted)
	return response.JSON(c, fiber.Map{"bucket": bucketName, "status": "resync started"})
}

func ReplicationStatus(c *fiber.Ctx) error {
	statuses, err := replication.Status(c.Query("bucket"))
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"targets": statuses})
}
