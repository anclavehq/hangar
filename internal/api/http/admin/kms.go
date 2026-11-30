package admin

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/service/sse"
)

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
	return response.JSON(c, key)
}

func ListKMSKeys(c *fiber.Ctx) error {
	keys, err := sse.ListKeys(c.UserContext())
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"keys": keys})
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
	return response.JSON(c, key)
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
	return response.JSON(c, key)
}
