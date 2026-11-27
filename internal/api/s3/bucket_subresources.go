package s3

import (
	"encoding/xml"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
)

var knownBucketSubresources = []string{
	"accelerate",
	"acl",
	"analytics",
	"cors",
	"encryption",
	"intelligent-tiering",
	"inventory",
	"lifecycle",
	"location",
	"logging",
	"metadataConfiguration",
	"metadataTable",
	"metrics",
	"notification",
	"object-lock",
	"ownershipControls",
	"policy",
	"policyStatus",
	"publicAccessBlock",
	"replication",
	"requestPayment",
	"session",
	"tagging",
	"uploads",
	"versioning",
	"versions",
	"website",
}

var listableBucketConfigurations = map[string]string{
	"analytics":           "ListBucketAnalyticsConfigurationResult",
	"intelligent-tiering": "ListBucketIntelligentTieringConfigurationsOutput",
	"inventory":           "ListInventoryConfigurationsResult",
	"metrics":             "ListMetricsConfigurationsResult",
}

type unconfiguredError struct {
	status  int
	code    string
	message string
}

var unconfiguredGetErrors = map[string]unconfiguredError{
	"publicAccessBlock": {fiber.StatusNotFound, "NoSuchPublicAccessBlockConfiguration", "The public access block configuration was not found"},
	"ownershipControls": {fiber.StatusNotFound, "OwnershipControlsNotFoundError", "The bucket ownership controls were not found"},
	"replication":       {fiber.StatusNotFound, "ReplicationConfigurationNotFoundError", "The replication configuration was not found"},
	"policyStatus":      {fiber.StatusNotFound, "NoSuchBucketPolicy", "The bucket policy does not exist"},
}

var deletableWhenUnconfigured = map[string]bool{
	"publicAccessBlock": true,
	"ownershipControls": true,
	"replication":       true,
}

type emptyConfigurationListXML struct {
	XMLName     xml.Name
	Xmlns       string `xml:"xmlns,attr,omitempty"`
	IsTruncated bool   `xml:"IsTruncated"`
}

type accelerateConfigurationXML struct {
	XMLName xml.Name `xml:"AccelerateConfiguration"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
}

func findBucketSubresource(c *fiber.Ctx) (string, bool) {
	args := c.Request().URI().QueryArgs()
	for _, name := range knownBucketSubresources {
		if args.Has(name) {
			return name, true
		}
	}
	return "", false
}

func handleUnsupportedBucketSubresource(c *fiber.Ctx, subresource string) error {
	name := c.Params("bucket")

	perm := auth.PermWrite
	if c.Method() == fiber.MethodGet {
		perm = auth.PermRead
	}

	if !hasPerm(c, perm) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	switch c.Method() {
	case fiber.MethodGet:
		return respondUnconfiguredGet(c, name, subresource)
	case fiber.MethodPut:
		return respondUnconfiguredPut(c, name, subresource)
	case fiber.MethodDelete:
		return respondUnconfiguredDelete(c, name, subresource)
	}

	return writeMethodNotAllowed(c, name)
}

func respondUnconfiguredGet(c *fiber.Ctx, name, subresource string) error {
	if e, ok := unconfiguredGetErrors[subresource]; ok {
		return writeError(c, e.status, e.code, e.message, "/"+name)
	}

	if root, ok := listableBucketConfigurations[subresource]; ok {
		if c.Query("id") != "" {
			return writeNoSuchConfiguration(c, name)
		}
		return writeXML(c, fiber.StatusOK, emptyConfigurationListXML{XMLName: xml.Name{Local: root}, Xmlns: xmlNamespace})
	}

	if subresource == "accelerate" {
		return writeXML(c, fiber.StatusOK, accelerateConfigurationXML{Xmlns: xmlNamespace})
	}

	return writeNotImplemented(c, name, subresource)
}

func respondUnconfiguredPut(c *fiber.Ctx, name, subresource string) error {
	switch subresource {
	case "location", "versions", "uploads", "policyStatus":
		return writeMethodNotAllowed(c, name)
	}
	return writeNotImplemented(c, name, subresource)
}

func respondUnconfiguredDelete(c *fiber.Ctx, name, subresource string) error {
	if deletableWhenUnconfigured[subresource] {
		return c.SendStatus(fiber.StatusNoContent)
	}

	if _, ok := listableBucketConfigurations[subresource]; ok {
		return writeNoSuchConfiguration(c, name)
	}

	return writeMethodNotAllowed(c, name)
}

func writeNoSuchConfiguration(c *fiber.Ctx, name string) error {
	return writeError(c, fiber.StatusNotFound, "NoSuchConfiguration", "The specified configuration does not exist.", "/"+name)
}

func writeNotImplemented(c *fiber.Ctx, name, subresource string) error {
	return writeError(c, fiber.StatusNotImplemented, "NotImplemented", "bucket "+subresource+" configuration is not supported", "/"+name)
}

func writeMethodNotAllowed(c *fiber.Ctx, name string) error {
	return writeError(c, fiber.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.", "/"+name)
}
