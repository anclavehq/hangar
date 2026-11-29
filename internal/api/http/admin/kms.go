package admin

import (
	"context"
	"encoding/json"
	"errors"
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
			return response.Error(c, fiber.StatusBadRequest, "Invalid JSON body")
		}
	}

	key, err := sse.CreateKey(c.UserContext(), req.ID, req.Description)

	target := req.ID
	if key != nil {
		target = key.ID
	}
	recordAdmin(c, "kms.create", "kms_key", target, err)

	if err != nil {
		return kmsError(c, err)
	}

	c.Status(fiber.StatusCreated)
	return response.JSON(c, key)
}

func ListKMSKeys(c *fiber.Ctx) error {
	keys, err := sse.ListKeys(c.UserContext())
	if err != nil {
		return kmsError(c, err)
	}
	return response.JSON(c, fiber.Map{"keys": keys})
}

func GetKMSKey(c *fiber.Ctx) error {
	id, err := url.PathUnescape(c.Params("id"))
	if err != nil {
		return response.Error(c, fiber.StatusBadRequest, "Invalid key id")
	}

	key, err := sse.KeyStatus(c.UserContext(), id)
	if err != nil {
		return kmsError(c, err)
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
		return response.Error(c, fiber.StatusBadRequest, "Invalid key id")
	}

	key, err := update(c.UserContext(), id)
	recordAdmin(c, action, "kms_key", id, err)

	if err != nil {
		return kmsError(c, err)
	}
	return response.JSON(c, key)
}

func kmsError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, sse.ErrKMSKeyNotFound):
		return response.Error(c, fiber.StatusNotFound, err.Error())
	case errors.Is(err, sse.ErrKMSKeyExists):
		return response.Error(c, fiber.StatusConflict, err.Error())
	case errors.Is(err, sse.ErrKMSKeyIDInvalid), errors.Is(err, sse.ErrKMSDescriptionTooLong):
		return response.Error(c, fiber.StatusBadRequest, err.Error())
	case errors.Is(err, sse.ErrKMSKeyDisabled):
		return response.Error(c, fiber.StatusConflict, err.Error())
	case errors.Is(err, sse.ErrKMSOperationUnsupported):
		return response.Error(c, fiber.StatusNotImplemented, err.Error())
	case errors.Is(err, sse.ErrKeyringMasterMissing), errors.Is(err, sse.ErrKMSUnavailable):
		return response.Error(c, fiber.StatusServiceUnavailable, err.Error())
	}
	return response.InternalError(c, err)
}
