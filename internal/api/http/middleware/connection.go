package middleware

import (
	"fmt"
	"runtime/debug"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/pkg/ioutils"
)

func ReleaseHeaderDeadline() fiber.Handler {
	return func(c *fiber.Ctx) error {
		ioutils.ReleaseHeaderDeadline(c.Context().Conn())
		return c.Next()
	}
}

func Recover() fiber.Handler {
	return func(c *fiber.Ctx) (err error) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}

			log.Error().Str("method", c.Method()).Str("path", c.Path()).Str("panic", fmt.Sprint(r)).Str("stack", string(debug.Stack())).Msg("HTTP handler panic")

			c.Response().ResetBody()
			err = fmt.Errorf("handler panic on %s %s: %v", c.Method(), c.Path(), r)
		}()

		return c.Next()
	}
}
