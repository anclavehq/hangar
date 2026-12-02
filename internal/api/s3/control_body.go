package s3

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/gofiber/fiber/v2"
)

var errControlBodyTooLarge = errors.New("control request body too large")

func readControlBody(c *fiber.Ctx) ([]byte, error) {
	return readBoundedBody(c, maxControlXMLBody)
}

func readBoundedBody(c *fiber.Ctx, limit int) ([]byte, error) {
	req := c.Request()
	if n := req.Header.ContentLength(); n > limit {
		return nil, fmt.Errorf("%w: content-length %d exceeds %d bytes", errControlBodyTooLarge, n, limit)
	}

	if !req.IsBodyStream() {
		body := req.Body()
		if len(body) > limit {
			return nil, fmt.Errorf("%w: %d bytes exceeds %d bytes", errControlBodyTooLarge, len(body), limit)
		}
		return body, nil
	}

	body, err := io.ReadAll(io.LimitReader(req.BodyStream(), int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read control request body: %w", err)
	}
	if len(body) > limit {
		return nil, fmt.Errorf("%w: streamed body exceeds %d bytes", errControlBodyTooLarge, limit)
	}

	return body, nil
}

func controlBodyError(c *fiber.Ctx, err error, resource string) error {
	c.Context().SetConnectionClose()

	switch {
	case errors.Is(err, errControlBodyTooLarge):
		return writeError(c, fiber.StatusBadRequest, "MaxMessageLengthExceeded", "Your request was too big.", resource)
	case errors.Is(err, os.ErrDeadlineExceeded):
		return writeError(c, fiber.StatusBadRequest, "RequestTimeout", "Your socket connection to the server was not read from or written to within the timeout period.", resource)
	default:
		return writeError(c, fiber.StatusBadRequest, "IncompleteBody", err.Error(), resource)
	}
}
