package admin

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/gofiber/fiber/v2"
)

// kmsKeyResponse is the admin view of a KMS key: sse.KMSKey is also part of the stored key record.
type kmsKeyResponse struct {
	ID            string `json:"id"`
	Description   string `json:"description"`
	CreatedAt     int64  `json:"created_at"`
	Enabled       bool   `json:"enabled"`
	LatestVersion int64  `json:"latest_version"`
}

func newKMSKeyResponse(key *sse.KMSKey) kmsKeyResponse {
	return kmsKeyResponse{
		ID:            key.ID,
		Description:   key.Description,
		CreatedAt:     key.CreatedAt,
		Enabled:       key.Enabled,
		LatestVersion: key.LatestVersion,
	}
}

type createKMSKeyRequest struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

func CreateKMSKey(c *fiber.Ctx) error {
	var req createKMSKeyRequest
	if body := c.Body(); len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return response.InvalidBody(c, "Invalid JSON body")
		}
	}

	key, err := sse.CreateKey(c.UserContext(), req.ID, req.Description)

	target := req.ID
	if key != nil {
		target = key.ID
	}
	recordAdmin(c, "kms.create", "kms_key", target, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, newKMSKeyResponse(key))
}

func ListKMSKeys(c *fiber.Ctx) error {
	keys, err := sse.ListKeys(c.UserContext())
	if err != nil {
		return response.ServiceError(c, err)
	}
	out := make([]kmsKeyResponse, 0, len(keys))
	for i := range keys {
		out = append(out, newKMSKeyResponse(&keys[i]))
	}
	return response.JSON(c, fiber.Map{"keys": out})
}

func GetKMSKey(c *fiber.Ctx) error {
	id, err := url.PathUnescape(c.Params("id"))
	if err != nil {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Invalid key id")
	}

	key, err := sse.KeyStatus(c.UserContext(), id)
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, newKMSKeyResponse(key))
}

func EnableKMSKey(c *fiber.Ctx) error {
	return updateKMSKey(c, "kms.enable", sse.EnableKey)
}

func DisableKMSKey(c *fiber.Ctx) error {
	return updateKMSKey(c, "kms.disable", sse.DisableKey)
}

func RotateKMSKey(c *fiber.Ctx) error {
	return updateKMSKey(c, "kms.rotate", sse.RotateKey)
}

func updateKMSKey(c *fiber.Ctx, action string, update func(ctx context.Context, id string) (*sse.KMSKey, error)) error {
	id, err := url.PathUnescape(c.Params("id"))
	if err != nil {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "Invalid key id")
	}

	key, err := update(c.UserContext(), id)
	recordAdmin(c, action, "kms_key", id, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, newKMSKeyResponse(key))
}
