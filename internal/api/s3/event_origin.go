package s3

import (
	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/events"
)

type requestOrigin struct {
	c *fiber.Ctx
}

func (r requestOrigin) ResolveOrigin() events.Origin {
	reqID, _ := r.c.Locals("s3_req_id").(string)
	return events.Origin{
		RequestID: reqID,
		Principal: currentKey(r.c),
		SourceIP:  clientip.Of(r.c),
	}
}
