package s3

import (
	"encoding/xml"
	"errors"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

func handleGetBucketVersioning(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	info, err := bucket.GetBucket(name)
	if err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	out := VersioningConfigurationXML{Xmlns: xmlNamespace}
	if info.VersioningEnabled {
		out.Status = "Enabled"
	} else if info.VersioningConfigured {
		out.Status = "Suspended"
	}

	return writeXML(c, fiber.StatusOK, out)
}

func handlePutBucketVersioning(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}
	if len(body) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty versioning body", "/"+name)
	}

	var in VersioningConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	var enabled bool
	switch in.Status {
	case "Enabled":
		enabled = true
	case "Suspended":
		enabled = false
	default:
		return writeError(c, fiber.StatusBadRequest, "IllegalVersioningConfigurationException", "invalid Status: must be Enabled or Suspended", "/"+name)
	}

	if _, err := bucket.UpdateVersioning(name, enabled); err != nil {
		if errors.Is(err, bucket.ErrVersioningLocked) {
			return writeError(c, fiber.StatusConflict, "InvalidBucketState", "An Object Lock configuration is present on this bucket, so the versioning state cannot be changed.", "/"+name)
		}
		if errors.Is(err, bucket.ErrVersioningReplicated) {
			return writeError(c, fiber.StatusConflict, "InvalidBucketState", "A replication configuration is present on this bucket, so the versioning state cannot be changed.", "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return sendEmptyOK(c)
}
