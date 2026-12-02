package s3

import (
	"bytes"
	"encoding/xml"
	"errors"
	"strings"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

type GranteeXML struct {
	XMLName     xml.Name `xml:"Grantee"`
	XmlnsXSI    string   `xml:"xmlns:xsi,attr,omitempty"`
	Type        string   `xml:"xsi:type,attr"`
	ID          string   `xml:"ID,omitempty"`
	DisplayName string   `xml:"DisplayName,omitempty"`
	URI         string   `xml:"URI,omitempty"`
}

type GrantXML struct {
	Grantee    GranteeXML `xml:"Grantee"`
	Permission string     `xml:"Permission"`
}

type AccessControlPolicyXML struct {
	XMLName           xml.Name   `xml:"AccessControlPolicy"`
	Xmlns             string     `xml:"xmlns,attr,omitempty"`
	Owner             Owner      `xml:"Owner"`
	AccessControlList []GrantXML `xml:"AccessControlList>Grant"`
}

type LoggingEnabledXML struct {
	TargetBucket string `xml:"TargetBucket"`
	TargetPrefix string `xml:"TargetPrefix,omitempty"`
}

type BucketLoggingStatusXML struct {
	XMLName        xml.Name           `xml:"BucketLoggingStatus"`
	Xmlns          string             `xml:"xmlns,attr,omitempty"`
	LoggingEnabled *LoggingEnabledXML `xml:"LoggingEnabled,omitempty"`
}

type RequestPaymentConfigurationXML struct {
	XMLName xml.Name `xml:"RequestPaymentConfiguration"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	Payer   string   `xml:"Payer"`
}

func defaultACL(c *fiber.Ctx) AccessControlPolicyXML {
	owner := Owner{ID: currentKey(c), DisplayName: currentKey(c)}
	return AccessControlPolicyXML{
		Xmlns: xmlNamespace,
		Owner: owner,
		AccessControlList: []GrantXML{{
			Grantee: GranteeXML{
				XmlnsXSI:    "http://www.w3.org/2001/XMLSchema-instance",
				Type:        "CanonicalUser",
				ID:          owner.ID,
				DisplayName: owner.DisplayName,
			},
			Permission: "FULL_CONTROL",
		}},
	}
}

const allUsersGroupURI = "http://acs.amazonaws.com/groups/global/AllUsers"

type aclKind int

const (
	aclUnsupported aclKind = iota
	aclPrivate
	aclPublicRead
)

func bucketACL(c *fiber.Ctx, public bool) AccessControlPolicyXML {
	policy := defaultACL(c)
	if public {
		policy.AccessControlList = append(policy.AccessControlList, GrantXML{
			Grantee:    GranteeXML{XmlnsXSI: "http://www.w3.org/2001/XMLSchema-instance", Type: "Group", URI: allUsersGroupURI},
			Permission: "READ",
		})
	}
	return policy
}

func handleGetBucketACL(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	info, err := bucket.GetBucket(name)
	if err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, bucketACL(c, info.Public))
}

func handlePutBucketACL(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	kind, err := classifyACLRequest(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	switch kind {
	case aclPrivate:
		if _, err := bucket.UpdatePublic(name, false); err != nil {
			return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
		}
	case aclPublicRead:
		if !hasPerm(c, auth.PermAdmin) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "Making a bucket public needs an admin access key", "/"+name)
		}
		_, err := bucket.UpdatePublic(name, true)
		if errors.Is(err, bucket.ErrPublicBucketBlocked) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "The public access block of the bucket forbids public ACLs", "/"+name)
		}
		if err != nil {
			return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
		}
	default:
		return writeError(c, fiber.StatusNotImplemented, "NotImplemented", "only the private and public-read canned ACLs are supported on buckets", "/"+name)
	}
	return sendEmptyOK(c)
}

func handleGetObjectACL(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, defaultACL(c))
}

func handlePutObjectACL(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	kind, err := classifyACLRequest(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name+"/"+key)
	}
	if kind != aclPrivate {
		return writeError(c, fiber.StatusNotImplemented, "NotImplemented", "only the private canned ACL is supported", "/"+name+"/"+key)
	}
	return sendEmptyOK(c)
}

func handleGetBucketLogging(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	out := BucketLoggingStatusXML{Xmlns: xmlNamespace}
	cfg, err := bucket.GetLogging(name)
	if err == nil && cfg != nil {
		out.LoggingEnabled = &LoggingEnabledXML{
			TargetBucket: cfg.TargetBucket,
			TargetPrefix: cfg.TargetPrefix,
		}
	}
	return writeXML(c, fiber.StatusOK, out)
}

func handlePutBucketLogging(c *fiber.Ctx) error {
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
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty logging body", "/"+name)
	}

	var in BucketLoggingStatusXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	if in.LoggingEnabled == nil {
		if err := bucket.DeleteLogging(name); err != nil {
			return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
		}
		return sendEmptyOK(c)
	}

	cfg := &bucket.LoggingConfig{
		TargetBucket: in.LoggingEnabled.TargetBucket,
		TargetPrefix: in.LoggingEnabled.TargetPrefix,
	}
	if err := bucket.PutLogging(name, cfg); err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func handleGetBucketWebsite(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetWebsite(name)
	if errors.Is(err, bucket.ErrWebsiteNotFound) {
		return writeError(c, fiber.StatusNotFound, "NoSuchWebsiteConfiguration", "The specified bucket does not have a website configuration", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, websiteConfigToXML(cfg))
}

func handlePutBucketWebsite(c *fiber.Ctx) error {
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
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty website body", "/"+name)
	}

	var in WebsiteConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	cfg, err := websiteConfigFromXML(&in)
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	if err := bucket.PutWebsite(name, cfg); err != nil {
		if errors.Is(err, bucket.ErrInvalidWebsite) {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func handleDeleteBucketWebsite(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	if err := bucket.DeleteWebsite(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func handleGetBucketRequestPayment(c *fiber.Ctx) error {
	name := c.Params("bucket")

	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, RequestPaymentConfigurationXML{Xmlns: xmlNamespace, Payer: "BucketOwner"})
}

func handlePutBucketRequestPayment(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func classifyACLRequest(c *fiber.Ctx) (aclKind, error) {
	for k := range c.Request().Header.All() {
		if strings.HasPrefix(strings.ToLower(string(k)), "x-amz-grant-") {
			return aclUnsupported, nil
		}
	}

	canned := strings.TrimSpace(c.Get("x-amz-acl"))
	body, err := readControlBody(c)
	if err != nil {
		return aclUnsupported, err
	}

	if canned != "" {
		if len(bytes.TrimSpace(body)) != 0 {
			return aclUnsupported, nil
		}
		switch canned {
		case "private":
			return aclPrivate, nil
		case "public-read":
			return aclPublicRead, nil
		}
		return aclUnsupported, nil
	}

	if isOwnerFullControlPolicy(body, currentKey(c)) {
		return aclPrivate, nil
	}
	return aclUnsupported, nil
}

type aclPolicyInputXML struct {
	Owner struct {
		ID string `xml:"ID"`
	} `xml:"Owner"`
	Grants []struct {
		Grantee struct {
			Type string `xml:"http://www.w3.org/2001/XMLSchema-instance type,attr"`
			ID   string `xml:"ID"`
		} `xml:"Grantee"`
		Permission string `xml:"Permission"`
	} `xml:"AccessControlList>Grant"`
}

func isOwnerFullControlPolicy(body []byte, ownerID string) bool {
	var policy aclPolicyInputXML
	if err := xml.Unmarshal(body, &policy); err != nil {
		return false
	}

	if policy.Owner.ID != "" && policy.Owner.ID != ownerID {
		return false
	}

	if len(policy.Grants) != 1 {
		return false
	}

	grant := policy.Grants[0]
	return grant.Permission == "FULL_CONTROL" &&
		grant.Grantee.Type == "CanonicalUser" &&
		grant.Grantee.ID == ownerID
}
