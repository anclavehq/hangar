package s3

import (
	"errors"
	"fmt"
	"io"

	"github.com/gofiber/fiber/v2"
)

var errControlBodyTooLarge = errors.New("control request body too large")

func readSettingBody(c *fiber.Ctx) ([]byte, error) {
	return readBoundedBody(c, maxSettingXMLBody)
}

func readBoundedBody(c *fiber.Ctx, limit int) ([]byte, error) {
	req := c.Request()
	if n := req.Header.ContentLength(); n > limit {
		return nil, fmt.Errorf("%w: content-length %d exceeds %d bytes", errControlBodyTooLarge, n, limit)
	}

	checked, _, err := prepareUploadBody(c)
	if err != nil {
		return nil, err
	}

	body, err := io.ReadAll(io.LimitReader(checked, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read control request body: %w", err)
	}
	if len(body) > limit {
		return nil, fmt.Errorf("%w: body exceeds %d bytes", errControlBodyTooLarge, limit)
	}

	return body, nil
}

func controlBodyError(c *fiber.Ctx, err error, resource string) error {
	c.Context().SetConnectionClose()

	if handled, response := uploadBodyErrorResponse(c, err, resource); handled {
		return response
	}

	switch {
	case errors.Is(err, errControlBodyTooLarge):
		return writeError(c, fiber.StatusBadRequest, "MaxMessageLengthExceeded", "Your request was too big.", resource)
	default:
		return writeError(c, fiber.StatusBadRequest, "IncompleteBody", err.Error(), resource)
	}
}
