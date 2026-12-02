package s3

import (
	"encoding/xml"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/policy"
)

const policyDecisionLocal = "s3_policy_decision"

var policyManagementActions = map[string]bool{
	"s3:GetBucketPolicy":    true,
	"s3:PutBucketPolicy":    true,
	"s3:DeleteBucketPolicy": true,
}

func policyMiddleware(c *fiber.Ctx) error {
	name := bucketFromPath(c.Path())
	if name == "" || c.Method() == fiber.MethodOptions {
		return c.Next()
	}

	anonymous := isAnonymous(c)
	readOnly := c.Method() == fiber.MethodGet || c.Method() == fiber.MethodHead

	info, err := bucket.GetBucket(name)
	if err != nil || !info.HasPolicy {
		return rejectAnonymousWrite(c, anonymous, readOnly)
	}

	if authorizedPerObject(c) {
		return c.Next()
	}

	_, doc, err := bucket.GetPolicy(name)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	action := s3Action(c, objectKey(c) != "")
	decision := doc.Evaluate(policy.Request{
		Principal: currentKey(c),
		Action:    action,
		Resource:  s3Resource(name, objectKey(c)),
		Context:   conditionContext(c, anonymous),
	})

	if decision == policy.Allowed && anonymous && info.RestrictsPublicPolicy() && doc.IsPublic() {
		decision = policy.NotApplicable
	}

	if decision == policy.Denied && !(policyManagementActions[action] && keyHasPerm(c, auth.PermAdmin)) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", c.Path())
	}

	c.Locals(policyDecisionLocal, decision)
	if decision == policy.Allowed {
		return c.Next()
	}
	return rejectAnonymousWrite(c, anonymous, readOnly)
}

func rejectAnonymousWrite(c *fiber.Ctx, anonymous, readOnly bool) error {
	if anonymous && !readOnly && !isPostPolicyUpload(c) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "anonymous access denied", c.Path())
	}
	return c.Next()
}

func policyAllows(c *fiber.Ctx) bool {
	decision, _ := c.Locals(policyDecisionLocal).(policy.Decision)
	return decision == policy.Allowed
}

func bucketFromPath(path string) string {
	trimmed := strings.TrimPrefix(path, "/")
	name, _, _ := strings.Cut(trimmed, "/")
	return name
}

func s3Resource(bucketName, key string) string {
	if key == "" {
		return policy.BucketResource(bucketName)
	}
	return policy.ObjectResource(bucketName, key)
}

func s3Action(c *fiber.Ctx, onObject bool) string {
	args := c.Request().URI().QueryArgs()
	has := func(name string) bool { return args.Has(name) }

	if onObject {
		return objectAction(c.Method(), has)
	}
	return bucketAction(c.Method(), has)
}

func objectAction(method string, has func(string) bool) string {
	versioned := has("versionId")

	switch method {
	case fiber.MethodGet, fiber.MethodHead:
		switch {
		case has("uploadId"):
			return "s3:ListMultipartUploadParts"
		case has("tagging") && versioned:
			return "s3:GetObjectVersionTagging"
		case has("tagging"):
			return "s3:GetObjectTagging"
		case has("acl"):
			return "s3:GetObjectAcl"
		case has("retention"):
			return "s3:GetObjectRetention"
		case has("legal-hold"):
			return "s3:GetObjectLegalHold"
		case has("attributes"):
			return "s3:GetObjectAttributes"
		case versioned:
			return "s3:GetObjectVersion"
		}
		return "s3:GetObject"

	case fiber.MethodPut:
		switch {
		case has("tagging"):
			return "s3:PutObjectTagging"
		case has("acl"):
			return "s3:PutObjectAcl"
		case has("retention"):
			return "s3:PutObjectRetention"
		case has("legal-hold"):
			return "s3:PutObjectLegalHold"
		}
		return "s3:PutObject"

	case fiber.MethodDelete:
		switch {
		case has("uploadId"):
			return "s3:AbortMultipartUpload"
		case has("tagging"):
			return "s3:DeleteObjectTagging"
		case versioned:
			return "s3:DeleteObjectVersion"
		}
		return "s3:DeleteObject"

	case fiber.MethodPost:
		if has("restore") {
			return "s3:RestoreObject"
		}
		return "s3:PutObject"
	}

	return "s3:" + strings.ToLower(method)
}

var bucketReadActions = map[string]string{
	"versions":          "s3:ListBucketVersions",
	"uploads":           "s3:ListBucketMultipartUploads",
	"location":          "s3:GetBucketLocation",
	"policy":            "s3:GetBucketPolicy",
	"policyStatus":      "s3:GetBucketPolicyStatus",
	"publicAccessBlock": "s3:GetBucketPublicAccessBlock",
	"cors":              "s3:GetBucketCORS",
	"lifecycle":         "s3:GetLifecycleConfiguration",
	"encryption":        "s3:GetEncryptionConfiguration",
	"versioning":        "s3:GetBucketVersioning",
	"tagging":           "s3:GetBucketTagging",
	"website":           "s3:GetBucketWebsite",
	"logging":           "s3:GetBucketLogging",
	"object-lock":       "s3:GetBucketObjectLockConfiguration",
	"acl":               "s3:GetBucketAcl",
	"notification":      "s3:GetBucketNotification",
	"replication":       "s3:GetReplicationConfiguration",
	"requestPayment":    "s3:GetBucketRequestPayment",
	"ownershipControls": "s3:GetBucketOwnershipControls",
	"analytics":         "s3:GetAnalyticsConfiguration",
	"inventory":         "s3:GetInventoryConfiguration",
	"metrics":           "s3:GetMetricsConfiguration",
}

var bucketWriteActions = map[string]string{
	"policy":            "s3:PutBucketPolicy",
	"publicAccessBlock": "s3:PutBucketPublicAccessBlock",
	"cors":              "s3:PutBucketCORS",
	"lifecycle":         "s3:PutLifecycleConfiguration",
	"encryption":        "s3:PutEncryptionConfiguration",
	"versioning":        "s3:PutBucketVersioning",
	"tagging":           "s3:PutBucketTagging",
	"website":           "s3:PutBucketWebsite",
	"logging":           "s3:PutBucketLogging",
	"object-lock":       "s3:PutBucketObjectLockConfiguration",
	"acl":               "s3:PutBucketAcl",
	"notification":      "s3:PutBucketNotification",
	"replication":       "s3:PutReplicationConfiguration",
	"requestPayment":    "s3:PutBucketRequestPayment",
	"ownershipControls": "s3:PutBucketOwnershipControls",
	"analytics":         "s3:PutAnalyticsConfiguration",
	"inventory":         "s3:PutInventoryConfiguration",
	"metrics":           "s3:PutMetricsConfiguration",
}

var bucketDeleteActions = map[string]string{
	"policy":            "s3:DeleteBucketPolicy",
	"publicAccessBlock": "s3:PutBucketPublicAccessBlock",
	"cors":              "s3:PutBucketCORS",
	"lifecycle":         "s3:PutLifecycleConfiguration",
	"encryption":        "s3:PutEncryptionConfiguration",
	"tagging":           "s3:PutBucketTagging",
	"website":           "s3:DeleteBucketWebsite",
	"replication":       "s3:PutReplicationConfiguration",
	"ownershipControls": "s3:PutBucketOwnershipControls",
	"analytics":         "s3:PutAnalyticsConfiguration",
	"inventory":         "s3:PutInventoryConfiguration",
	"metrics":           "s3:PutMetricsConfiguration",
}

func bucketAction(method string, has func(string) bool) string {
	switch method {
	case fiber.MethodGet, fiber.MethodHead:
		if action, ok := subresourceAction(bucketReadActions, has); ok {
			return action
		}
		return "s3:ListBucket"

	case fiber.MethodPut:
		if action, ok := subresourceAction(bucketWriteActions, has); ok {
			return action
		}
		return "s3:CreateBucket"

	case fiber.MethodDelete:
		if action, ok := subresourceAction(bucketDeleteActions, has); ok {
			return action
		}
		return "s3:DeleteBucket"

	case fiber.MethodPost:
		if has("delete") {
			return "s3:DeleteObject"
		}
		return "s3:PutObject"
	}

	return "s3:" + strings.ToLower(method)
}

func subresourceAction(actions map[string]string, has func(string) bool) (string, bool) {
	for sub, action := range actions {
		if has(sub) {
			return action, true
		}
	}
	return "", false
}

var requestConditionHeaders = map[string]string{
	"aws:referer":                 fiber.HeaderReferer,
	"aws:useragent":               fiber.HeaderUserAgent,
	"s3:x-amz-content-sha256":     "x-amz-content-sha256",
	"s3:x-amz-copy-source":        "x-amz-copy-source",
	"s3:x-amz-metadata-directive": "x-amz-metadata-directive",
}

var objectConditionFields = map[string]string{
	"s3:x-amz-server-side-encryption":                "x-amz-server-side-encryption",
	"s3:x-amz-server-side-encryption-aws-kms-key-id": "x-amz-server-side-encryption-aws-kms-key-id",
	"s3:x-amz-acl":                     "x-amz-acl",
	"s3:x-amz-storage-class":           "x-amz-storage-class",
	"s3:object-lock-mode":              "x-amz-object-lock-mode",
	"s3:object-lock-retain-until-date": "x-amz-object-lock-retain-until-date",
	"s3:object-lock-legal-hold":        "x-amz-object-lock-legal-hold",
}

func conditionContext(c *fiber.Ctx, anonymous bool) map[string][]string {
	return buildConditionContext(c, anonymous, requestHeaderLookup(c), requestTagKeys(c.Get("x-amz-tagging")))
}

// postConditionContext reads the object fields of a browser POST upload from its signed form,
// where they live instead of in headers; a form field wins over a header of the same name.
func postConditionContext(c *fiber.Ctx, form fieldLookup) map[string][]string {
	fields := func(name string) string {
		if v := form(name); v != "" {
			return v
		}
		return c.Get(name)
	}

	tagKeys := postTagKeys(form("tagging"))
	if len(tagKeys) == 0 {
		tagKeys = requestTagKeys(c.Get("x-amz-tagging"))
	}
	return buildConditionContext(c, false, fields, tagKeys)
}

func buildConditionContext(c *fiber.Ctx, anonymous bool, fields fieldLookup, tagKeys []string) map[string][]string {
	now := time.Now().UTC()

	ctx := map[string][]string{
		"aws:sourceip":        {clientip.Of(c)},
		"aws:securetransport": {strconv.FormatBool(c.Protocol() == "https")},
		"aws:currenttime":     {now.Format(time.RFC3339)},
		"aws:epochtime":       {strconv.FormatInt(now.Unix(), 10)},
		"aws:principaltype":   {principalType(anonymous)},
	}

	for key, header := range requestConditionHeaders {
		if v := c.Get(header); v != "" {
			ctx[key] = []string{v}
		}
	}
	for key, field := range objectConditionFields {
		if v := fields(field); v != "" {
			ctx[key] = []string{v}
		}
	}

	queries := map[string]string{
		"s3:prefix":    "prefix",
		"s3:delimiter": "delimiter",
		"s3:max-keys":  "max-keys",
		"s3:versionid": "versionId",
	}
	for key, query := range queries {
		if c.Request().URI().QueryArgs().Has(query) {
			ctx[key] = []string{c.Query(query)}
		}
	}

	if len(tagKeys) > 0 {
		ctx["s3:requestobjecttagkeys"] = tagKeys
	}

	if !anonymous {
		ctx["s3:signatureversion"] = []string{"AWS4-HMAC-SHA256"}
		ctx["s3:authtype"] = []string{authType(c)}
	}

	return ctx
}

func principalType(anonymous bool) string {
	if anonymous {
		return "Anonymous"
	}
	return "User"
}

func authType(c *fiber.Ctx) string {
	if c.Query("X-Amz-Signature") != "" {
		return "REST-QUERY-STRING"
	}
	return "REST-HEADER"
}

func postTagKeys(document string) []string {
	var in TaggingXML
	if document == "" || xml.Unmarshal([]byte(document), &in) != nil {
		return nil
	}

	var keys []string
	for _, t := range storageTagsFromXML(&in) {
		keys = append(keys, t.Key)
	}
	return keys
}

func requestTagKeys(tagging string) []string {
	if tagging == "" {
		return nil
	}

	var keys []string
	for _, pair := range strings.Split(tagging, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

type policyStatusXML struct {
	XMLName  xml.Name `xml:"PolicyStatus"`
	Xmlns    string   `xml:"xmlns,attr,omitempty"`
	IsPublic bool     `xml:"IsPublic"`
}

type publicAccessBlockXML struct {
	XMLName               xml.Name `xml:"PublicAccessBlockConfiguration"`
	Xmlns                 string   `xml:"xmlns,attr,omitempty"`
	BlockPublicAcls       bool     `xml:"BlockPublicAcls"`
	IgnorePublicAcls      bool     `xml:"IgnorePublicAcls"`
	BlockPublicPolicy     bool     `xml:"BlockPublicPolicy"`
	RestrictPublicBuckets bool     `xml:"RestrictPublicBuckets"`
}

func denyBucketAccess(c *fiber.Ctx, name, perm string) (bool, error) {
	if !hasPerm(c, perm) || !keyAllowsBucket(c, name) {
		return true, writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return true, writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return false, nil
}

func denyAccessControlChange(c *fiber.Ctx, name string) (bool, error) {
	if !keyHasPerm(c, auth.PermAdmin) || !keyScopeAllows(c, name) {
		return true, writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return true, writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	return false, nil
}

func handleGetBucketPolicy(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyBucketAccess(c, name, auth.PermRead); denied {
		return resp
	}

	raw, _, err := bucket.GetPolicy(name)
	if errors.Is(err, bucket.ErrNoBucketPolicy) {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucketPolicy", "The bucket policy does not exist", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Status(fiber.StatusOK).Send(raw)
}

func handlePutBucketPolicy(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyAccessControlChange(c, name); denied {
		return resp
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	err = bucket.PutPolicy(name, body)
	switch {
	case err == nil:
		return c.SendStatus(fiber.StatusNoContent)
	case errors.Is(err, policy.ErrMalformedPolicy), errors.Is(err, policy.ErrPolicyTooLarge):
		return writeError(c, fiber.StatusBadRequest, "MalformedPolicy", err.Error(), "/"+name)
	case errors.Is(err, bucket.ErrPublicPolicyBlocked):
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", "/"+name)
	}
	return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
}

func handleDeleteBucketPolicy(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyAccessControlChange(c, name); denied {
		return resp
	}

	if err := bucket.DeletePolicy(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func handleGetBucketPolicyStatus(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyBucketAccess(c, name, auth.PermRead); denied {
		return resp
	}

	_, doc, err := bucket.GetPolicy(name)
	if errors.Is(err, bucket.ErrNoBucketPolicy) {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucketPolicy", "The bucket policy does not exist", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, policyStatusXML{Xmlns: xmlNamespace, IsPublic: doc.IsPublic()})
}

func handleGetPublicAccessBlock(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyBucketAccess(c, name, auth.PermRead); denied {
		return resp
	}

	cfg, err := bucket.GetPublicAccessBlock(name)
	if errors.Is(err, bucket.ErrNoPublicAccessBlock) {
		return writeError(c, fiber.StatusNotFound, "NoSuchPublicAccessBlockConfiguration", "The public access block configuration was not found", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, publicAccessBlockXML{
		Xmlns:                 xmlNamespace,
		BlockPublicAcls:       cfg.BlockPublicAcls,
		IgnorePublicAcls:      cfg.IgnorePublicAcls,
		BlockPublicPolicy:     cfg.BlockPublicPolicy,
		RestrictPublicBuckets: cfg.RestrictPublicBuckets,
	})
}

func handlePutPublicAccessBlock(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyAccessControlChange(c, name); denied {
		return resp
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	var in publicAccessBlockXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	cfg := bucket.PublicAccessBlock{
		BlockPublicAcls:       in.BlockPublicAcls,
		IgnorePublicAcls:      in.IgnorePublicAcls,
		BlockPublicPolicy:     in.BlockPublicPolicy,
		RestrictPublicBuckets: in.RestrictPublicBuckets,
	}
	if err := bucket.PutPublicAccessBlock(name, cfg); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}

func handleDeletePublicAccessBlock(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if denied, resp := denyAccessControlChange(c, name); denied {
		return resp
	}

	if err := bucket.DeletePublicAccessBlock(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
