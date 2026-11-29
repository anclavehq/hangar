package admin

import (
	"encoding/json"
	"errors"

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

	target, err := replication.AddTarget(c.Context(), bucketName, in)
	recordAdmin(c, "replication.target.add", "bucket", bucketName, err)

	if err != nil {
		return replicationError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, target)
}

func ListRemoteTargets(c *fiber.Ctx) error {
	targets, err := replication.ListTargets(c.Params("bucket"))
	if err != nil {
		return replicationError(c, err)
	}
	return response.JSON(c, fiber.Map{"targets": targets})
}

func RemoveRemoteTarget(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")
	id := c.Params("id")

	err := replication.RemoveTarget(bucketName, id)
	recordAdmin(c, "replication.target.remove", "bucket", bucketName+"/"+id, err)

	if err != nil {
		return replicationError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func replicationError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, bucketService.ErrBucketNotFound),
		errors.Is(err, bucketService.ErrRemoteTargetNotFound),
		errors.Is(err, bucketService.ErrReplicationNotFound):
		return response.Error(c, fiber.StatusNotFound, err.Error())
	case errors.Is(err, bucketService.ErrRemoteTargetExists),
		errors.Is(err, bucketService.ErrRemoteTargetInUse):
		return response.Error(c, fiber.StatusConflict, err.Error())
	case errors.Is(err, replication.ErrTargetInvalid),
		errors.Is(err, replication.ErrTargetNotVersioned),
		errors.Is(err, bucketService.ErrReplicationNeedsVersioning):
		return response.Error(c, fiber.StatusBadRequest, err.Error())
	case errors.Is(err, replication.ErrTargetUnreachable):
		return response.Error(c, fiber.StatusBadGateway, err.Error())
	case errors.Is(err, replication.ErrMasterKeyMissing):
		return response.Error(c, fiber.StatusServiceUnavailable, err.Error())
	}
	return response.InternalError(c, err)
}
