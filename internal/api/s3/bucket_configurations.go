package s3

import (
	"encoding/xml"
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

// Hangar produces no inventory report, analytics export or request metrics, so these documents
// are stored and returned as written and nothing reads them.
type bucketConfigurationSpec struct {
	kind        bucket.ConfigurationKind
	subresource string
	root        string
	listRoot    string
}

var bucketConfigurationSpecs = []bucketConfigurationSpec{
	{bucket.ConfigurationAnalytics, "analytics", "AnalyticsConfiguration", "ListBucketAnalyticsConfigurationResult"},
	{bucket.ConfigurationInventory, "inventory", "InventoryConfiguration", "ListInventoryConfigurationsResult"},
	{bucket.ConfigurationMetrics, "metrics", "MetricsConfiguration", "ListMetricsConfigurationsResult"},
}

type configurationDocumentXML struct {
	XMLName xml.Name
	Xmlns   string `xml:"xmlns,attr,omitempty"`
	Inner   string `xml:",innerxml"`
}

type configurationListXML struct {
	XMLName     xml.Name
	Xmlns       string `xml:"xmlns,attr,omitempty"`
	IsTruncated bool   `xml:"IsTruncated"`
	Inner       string `xml:",innerxml"`
}

func findBucketConfigurationSpec(c *fiber.Ctx) (bucketConfigurationSpec, bool) {
	args := c.Request().URI().QueryArgs()
	for _, spec := range bucketConfigurationSpecs {
		if args.Has(spec.subresource) {
			return spec, true
		}
	}
	return bucketConfigurationSpec{}, false
}

func handleBucketConfiguration(c *fiber.Ctx, spec bucketConfigurationSpec) error {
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

	id := c.Query("id")

	switch c.Method() {
	case fiber.MethodGet:
		if id == "" {
			return listBucketConfigurations(c, name, spec)
		}
		return getBucketConfiguration(c, name, id, spec)
	case fiber.MethodPut:
		return putBucketConfiguration(c, name, id, spec)
	case fiber.MethodDelete:
		return deleteBucketConfiguration(c, name, id, spec)
	}

	return writeMethodNotAllowed(c, name)
}

func putBucketConfiguration(c *fiber.Ctx, name, id string, spec bucketConfigurationSpec) error {
	if id == "" {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "the id query parameter is required", "/"+name)
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	var doc struct {
		XMLName xml.Name
		ID      string `xml:"Id"`
		Inner   string `xml:",innerxml"`
	}
	if err := xml.Unmarshal(body, &doc); err != nil || doc.XMLName.Local != spec.root {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "the body must be a "+spec.root+" document", "/"+name)
	}
	if doc.ID != id {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "the Id in the body does not match the id query parameter", "/"+name)
	}

	err = bucket.PutConfiguration(name, spec.kind, id, []byte(doc.Inner))
	if errors.Is(err, bucket.ErrInvalidArgument) {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func getBucketConfiguration(c *fiber.Ctx, name, id string, spec bucketConfigurationSpec) error {
	document, err := bucket.GetConfiguration(name, spec.kind, id)
	if errors.Is(err, bucket.ErrConfigurationNotFound) {
		return writeNoSuchConfiguration(c, name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, configurationDocumentXML{XMLName: xml.Name{Local: spec.root}, Xmlns: xmlNamespace, Inner: string(document)})
}

func listBucketConfigurations(c *fiber.Ctx, name string, spec bucketConfigurationSpec) error {
	documents, err := bucket.ListConfigurations(name, spec.kind)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	var inner []byte
	for _, document := range documents {
		inner = append(inner, "<"+spec.root+">"...)
		inner = append(inner, document...)
		inner = append(inner, "</"+spec.root+">"...)
	}

	return writeXML(c, fiber.StatusOK, configurationListXML{XMLName: xml.Name{Local: spec.listRoot}, Xmlns: xmlNamespace, Inner: string(inner)})
}

func deleteBucketConfiguration(c *fiber.Ctx, name, id string, spec bucketConfigurationSpec) error {
	if id == "" {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "the id query parameter is required", "/"+name)
	}

	err := bucket.DeleteConfiguration(name, spec.kind, id)
	if errors.Is(err, bucket.ErrConfigurationNotFound) {
		return writeNoSuchConfiguration(c, name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
