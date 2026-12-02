package s3

import (
	"strconv"
	"strings"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/audit"
)

var auditedBucketSubresources = []string{
	"acl",
	"analytics",
	"cors",
	"encryption",
	"inventory",
	"lifecycle",
	"logging",
	"metrics",
	"notification",
	"object-lock",
	"ownershipControls",
	"policy",
	"publicAccessBlock",
	"replication",
	"requestPayment",
	"tagging",
	"versioning",
	"website",
}

func auditMiddleware(c *fiber.Ctx) error {
	err := c.Next()

	method := c.Method()
	if method != fiber.MethodPut && method != fiber.MethodDelete {
		return err
	}

	name := bucketFromPath(c.Path())
	if name == "" || objectKey(c) != "" || !audit.Enabled() {
		return err
	}

	recordBucketChange(c, name, bucketChangeAction(c))
	return err
}

func bucketChangeAction(c *fiber.Ctx) string {
	verb := "put"
	if c.Method() == fiber.MethodDelete {
		verb = "delete"
	}

	args := c.Request().URI().QueryArgs()
	for _, sub := range auditedBucketSubresources {
		if args.Has(sub) {
			return "s3.bucket." + strings.ToLower(sub) + "." + verb
		}
	}

	if verb == "put" {
		return "s3.bucket.create"
	}
	return "s3.bucket.delete"
}

func recordBucketChange(c *fiber.Ctx, name, action string) {
	status := c.Response().StatusCode()

	ev := audit.Event{
		Actor:      currentKey(c),
		ActorType:  audit.ActorTypeS3Key,
		Action:     action,
		TargetType: "bucket",
		Target:     name,
		Result:     audit.ResultSuccess,
		IP:         clientip.Of(c),
		UserAgent:  string(c.Request().Header.UserAgent()),
	}

	if reqID, ok := c.Locals("s3_req_id").(string); ok {
		ev.RequestID = reqID
	}

	if extra := auditIdentity(c); extra != nil {
		ev.Extra = extra
	}

	if status >= fiber.StatusBadRequest {
		ev.Result = audit.ResultError
		ev.Error = "HTTP " + strconv.Itoa(status)
	}

	audit.Record(ev)
}
