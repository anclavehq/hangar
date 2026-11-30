package middleware

import (
	"fmt"
	"io"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/api/http/response"
)

const (
	MaxJSONBodyBytes = 1 << 20

	rejectedBodyDrainBytes = 8 << 20
)

func LimitBody(maxBytes int64) fiber.Handler {
	return func(c *fiber.Ctx) error {
		req := c.Request()
		stream := req.BodyStream()

		if int64(req.Header.ContentLength()) > maxBytes {
			return rejectOversizedBody(c, stream)
		}

		if stream == nil {
			if int64(len(req.Body())) > maxBytes {
				return rejectOversizedBody(c, nil)
			}
			return c.Next()
		}

		body, err := io.ReadAll(io.LimitReader(stream, maxBytes+1))
		if err != nil {
			return fmt.Errorf("read request body: %w", err)
		}
		if int64(len(body)) > maxBytes {
			return rejectOversizedBody(c, stream)
		}

		req.SetBody(body)

		return c.Next()
	}
}

func rejectOversizedBody(c *fiber.Ctx, stream io.Reader) error {
	if !drainRejectedBody(stream) {
		c.Context().SetConnectionClose()
	}
	return response.Error(c, fiber.StatusRequestEntityTooLarge, response.CodeEntityTooLarge, "Request body too large")
}

func drainRejectedBody(stream io.Reader) bool {
	if stream == nil {
		return true
	}

	drained, err := io.Copy(io.Discard, io.LimitReader(stream, rejectedBodyDrainBytes+1))
	return err == nil && drained <= rejectedBodyDrainBytes
}
