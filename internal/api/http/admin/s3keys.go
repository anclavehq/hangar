package admin

import (
	"encoding/json"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/gofiber/fiber/v2"
)

type createS3KeyRequest struct {
	Permissions []string `json:"permissions"`
	Buckets     []string `json:"buckets"`
	User        string   `json:"user"`
}

type updateS3KeyRequest struct {
	Permissions []string `json:"permissions"`
	Buckets     []string `json:"buckets"`
}

type s3KeyResponse struct {
	AccessKeyID    string   `json:"access_key_id"`
	SecretKey      string   `json:"secret_key,omitempty"`
	Permissions    []string `json:"permissions"`
	Buckets        []string `json:"buckets"`
	BucketsRevoked bool     `json:"buckets_revoked"`
	CreatedAt      int64    `json:"created_at"`
	User           string   `json:"user,omitempty"`
}

func CreateS3Key(c *fiber.Ctx) error {
	var req createS3KeyRequest
	body := c.Body()
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return response.InvalidBody(c, "Invalid JSON body")
		}
	}
	if req.User != "" && (len(req.Permissions) > 0 || len(req.Buckets) > 0) {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "A user key takes no permissions or buckets: they come from the policies of the user")
	}
	if req.User == "" && len(req.Permissions) == 0 {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Permissions required")
	}

	k, err := createKey(req)

	action, target := "s3key.create", ""
	if k != nil {
		target = k.AccessKeyID
	}
	if req.User != "" {
		action, target = "iam.user.key.create", req.User
	}
	recordAdmin(c, action, "s3key", target, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, s3KeyResponse{
		AccessKeyID: k.AccessKeyID,
		SecretKey:   k.SecretKey,
		Permissions: k.Permissions,
		Buckets:     k.Buckets,
		CreatedAt:   k.CreatedAt,
		User:        k.User,
	})
}

func createKey(req createS3KeyRequest) (*auth.S3Key, error) {
	if req.User != "" {
		return iam.CreateUserKey(req.User)
	}
	return auth.CreateS3Key(req.Permissions, req.Buckets)
}

func ListS3Keys(c *fiber.Ctx) error {
	keys, err := auth.ListS3Keys()
	if err != nil {
		return response.ServiceError(c, err)
	}
	out := make([]s3KeyResponse, 0, len(keys))
	for _, k := range keys {
		out = append(out, s3KeyResponse{
			AccessKeyID:    k.AccessKeyID,
			Permissions:    k.Permissions,
			Buckets:        k.Buckets,
			BucketsRevoked: k.BucketsRevoked,
			CreatedAt:      k.CreatedAt,
			User:           k.User,
		})
	}
	return response.JSON(c, fiber.Map{"keys": out, "count": len(out)})
}

func UpdateS3Key(c *fiber.Ctx) error {
	id := c.Params("id")
	if id == "" {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Missing access key id")
	}

	var req updateS3KeyRequest
	body := c.Body()
	if len(body) == 0 {
		return response.InvalidBody(c, "Body required")
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}
	if len(req.Permissions) == 0 {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Permissions required")
	}

	k, err := auth.UpdateS3Key(id, req.Permissions, req.Buckets)

	recordAdmin(c, "s3key.update", "s3key", id, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	return response.JSON(c, s3KeyResponse{
		AccessKeyID: k.AccessKeyID,
		Permissions: k.Permissions,
		Buckets:     k.Buckets,
		CreatedAt:   k.CreatedAt,
	})
}

func DeleteS3Key(c *fiber.Ctx) error {
	id := c.Params("id")
	if id == "" {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Missing access key id")
	}
	err := auth.RevokeS3Key(id)

	recordAdmin(c, "s3key.delete", "s3key", id, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	return c.SendStatus(fiber.StatusNoContent)
}
