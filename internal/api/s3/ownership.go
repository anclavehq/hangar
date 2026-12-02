package s3

import (
	"encoding/xml"
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

type ownershipControlsXML struct {
	XMLName xml.Name           `xml:"OwnershipControls"`
	Xmlns   string             `xml:"xmlns,attr,omitempty"`
	Rules   []ownershipRuleXML `xml:"Rule"`
}

type ownershipRuleXML struct {
	ObjectOwnership string `xml:"ObjectOwnership"`
}

func handlePutBucketOwnershipControls(c *fiber.Ctx) error {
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

	var in ownershipControlsXML
	if err := xml.Unmarshal(body, &in); err != nil || len(in.Rules) != 1 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "the ownership controls need exactly one Rule", "/"+name)
	}

	err = bucket.PutOwnershipControls(name, bucket.OwnershipControls{ObjectOwnership: in.Rules[0].ObjectOwnership})
	if errors.Is(err, bucket.ErrInvalidArgument) {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func handleGetBucketOwnershipControls(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	controls, err := bucket.GetOwnershipControls(name)
	if errors.Is(err, bucket.ErrOwnershipControlsNotFound) {
		return writeError(c, fiber.StatusNotFound, "OwnershipControlsNotFoundError", "The bucket ownership controls were not found", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, ownershipControlsXML{
		Xmlns: xmlNamespace,
		Rules: []ownershipRuleXML{{ObjectOwnership: controls.ObjectOwnership}},
	})
}

func handleDeleteBucketOwnershipControls(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	if err := bucket.DeleteOwnershipControls(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
