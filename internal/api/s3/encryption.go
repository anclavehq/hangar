package s3

import (
	"encoding/xml"
	"errors"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/gofiber/fiber/v2"
)

type SSEByDefault struct {
	SSEAlgorithm   string `xml:"SSEAlgorithm"`
	KMSMasterKeyID string `xml:"KMSMasterKeyID,omitempty"`
}

type SSERuleXML struct {
	ApplyServerSideEncryptionByDefault SSEByDefault `xml:"ApplyServerSideEncryptionByDefault"`
	BucketKeyEnabled                   bool         `xml:"BucketKeyEnabled,omitempty"`
}

type ServerSideEncryptionConfigurationXML struct {
	XMLName xml.Name     `xml:"ServerSideEncryptionConfiguration"`
	Xmlns   string       `xml:"xmlns,attr,omitempty"`
	Rules   []SSERuleXML `xml:"Rule"`
}

func toEncryptionXML(cfg *bucket.EncryptionConfig) ServerSideEncryptionConfigurationXML {
	return ServerSideEncryptionConfigurationXML{
		Xmlns: xmlNamespace,
		Rules: []SSERuleXML{{
			ApplyServerSideEncryptionByDefault: SSEByDefault{
				SSEAlgorithm:   cfg.Algorithm,
				KMSMasterKeyID: cfg.KMSKeyID,
			},
			BucketKeyEnabled: cfg.BucketKeyEnabled,
		}},
	}
}

func fromEncryptionXML(in *ServerSideEncryptionConfigurationXML) (*bucket.EncryptionConfig, error) {
	if len(in.Rules) == 0 {
		return nil, errors.New("at least one Rule required")
	}

	rule := in.Rules[0]
	return &bucket.EncryptionConfig{
		Algorithm:        rule.ApplyServerSideEncryptionByDefault.SSEAlgorithm,
		KMSKeyID:         rule.ApplyServerSideEncryptionByDefault.KMSMasterKeyID,
		BucketKeyEnabled: rule.BucketKeyEnabled,
	}, nil
}

func handleGetBucketEncryption(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetEncryption(name)
	if err != nil {
		if errors.Is(err, bucket.ErrEncryptionNotFound) {
			return writeError(c, fiber.StatusNotFound, "ServerSideEncryptionConfigurationNotFoundError", "The server side encryption configuration was not found", "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, toEncryptionXML(cfg))
}

func handlePutBucketEncryption(c *fiber.Ctx) error {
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
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty encryption body", "/"+name)
	}

	var in ServerSideEncryptionConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	cfg, err := fromEncryptionXML(&in)
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
	}

	if err := bucket.PutEncryption(name, cfg); err != nil {
		if errors.Is(err, bucket.ErrEncryptionAlgorithmInvalid) || errors.Is(err, sse.ErrKMSKeyIDInvalid) {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return sendEmptyOK(c)
}

func handleDeleteBucketEncryption(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	if err := bucket.DeleteEncryption(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return c.SendStatus(fiber.StatusNoContent)
}
