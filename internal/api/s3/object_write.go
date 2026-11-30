package s3

import (
	"strings"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/gofiber/fiber/v2"
)

type errorResponse func() error

func writeConditions(c *fiber.Ctx) object.WriteConditions {
	return object.WriteConditions{
		IfMatch:     c.Get("If-Match"),
		IfNoneMatch: c.Get("If-None-Match"),
	}
}

func writePreconditionFailed(c *fiber.Ctx, resource string) error {
	return writeError(c, fiber.StatusPreconditionFailed, "PreconditionFailed", "At least one of the preconditions you specified did not hold", resource)
}

func requireObjectLockBucket(c *fiber.Ctx, bucketName, key string, retention *object.RetentionInput, legalHold bool) errorResponse {
	if retention == nil && !legalHold {
		return nil
	}

	info, err := bucket.GetBucket(bucketName)
	if err == nil && info.ObjectLockEnabled {
		return nil
	}

	return func() error {
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", "Object Lock not enabled on bucket", "/"+bucketName+"/"+key)
	}
}

func objectLockFields(c *fiber.Ctx, bucketName, key string) (*object.RetentionInput, bool, errorResponse) {
	retention, legalHold, err := parseObjectLockPutHeaders(c)
	if err != nil {
		return nil, false, func() error {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+bucketName+"/"+key)
		}
	}

	if errResp := requireObjectLockBucket(c, bucketName, key, retention, legalHold); errResp != nil {
		return nil, false, errResp
	}
	return retention, legalHold, nil
}

func initiateMultipartRequest(c *fiber.Ctx, bucketName, key string) (*object.InitiateMultipartRequest, errorResponse) {
	resource := "/" + bucketName + "/" + key

	retention, legalHold, errResp := objectLockFields(c, bucketName, key)
	if errResp != nil {
		return nil, errResp
	}

	tags, err := parseTaggingHeader(c.Get("x-amz-tagging"))
	if err != nil {
		return nil, func() error { return writeError(c, fiber.StatusBadRequest, "InvalidTag", err.Error(), resource) }
	}

	headers, err := objectHeadersFromRequest(c)
	if err != nil {
		return nil, func() error { return objectHeadersErrorResponse(c, err, resource) }
	}

	algo := strings.ToLower(strings.TrimSpace(c.Get("x-amz-checksum-algorithm")))
	if _, known := checksumDigestSizes[algo]; algo != "" && !known {
		return nil, func() error {
			return writeError(c, fiber.StatusBadRequest, "InvalidRequest", "unsupported x-amz-checksum-algorithm", resource)
		}
	}

	req := &object.InitiateMultipartRequest{
		Bucket:              bucketName,
		Key:                 key,
		ContentType:         string(c.Request().Header.ContentType()),
		Headers:             headers,
		Tags:                tags,
		ChecksumAlgorithm:   algo,
		ObjectLockLegalHold: legalHold,
	}
	if retention != nil {
		req.ObjectLockMode = retention.Mode
		req.ObjectLockRetainUntilMilli = retention.RetainUntilMilli
	}
	return req, nil
}

func copyDirective(c *fiber.Ctx, header string) (string, bool) {
	switch d := strings.ToUpper(strings.TrimSpace(c.Get(header))); d {
	case "", object.DirectiveCopy:
		return object.DirectiveCopy, true
	case object.DirectiveReplace:
		return d, true
	}
	return "", false
}

func copyObjectRequest(c *fiber.Ctx, dstBucket, dstKey string) (*object.CopyObjectRequest, errorResponse) {
	resource := "/" + dstBucket + "/" + dstKey

	if st := checkConditionalWrite(c, dstBucket, dstKey, object.GetMetadata); st != 0 {
		return nil, func() error { return writePreconditionFailed(c, resource) }
	}

	metadataDirective, ok := copyDirective(c, "x-amz-metadata-directive")
	if !ok {
		return nil, func() error {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "Unknown metadata directive.", resource)
		}
	}

	taggingDirective, ok := copyDirective(c, "x-amz-tagging-directive")
	if !ok {
		return nil, func() error {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "Unknown tagging directive.", resource)
		}
	}

	retention, legalHold, errResp := objectLockFields(c, dstBucket, dstKey)
	if errResp != nil {
		return nil, errResp
	}

	redirectLocation, err := websiteRedirectFromRequest(c)
	if err != nil {
		return nil, func() error { return objectHeadersErrorResponse(c, err, resource) }
	}

	req := &object.CopyObjectRequest{
		DstBucket:           dstBucket,
		DstKey:              dstKey,
		MetadataDirective:   metadataDirective,
		TaggingDirective:    taggingDirective,
		ContentType:         string(c.Request().Header.ContentType()),
		Conditions:          parseCopyConditions(c),
		DstConditions:       writeConditions(c),
		ObjectLockLegalHold: legalHold,

		WebsiteRedirectLocation: redirectLocation,
	}
	if retention != nil {
		req.ObjectLockMode = retention.Mode
		req.ObjectLockRetainUntilMilli = retention.RetainUntilMilli
	}

	if metadataDirective == object.DirectiveReplace {
		headers, err := objectHeadersFromRequest(c)
		if err != nil {
			return nil, func() error { return objectHeadersErrorResponse(c, err, resource) }
		}
		req.Headers = headers
	}

	if taggingDirective == object.DirectiveReplace {
		tags, err := parseTaggingHeader(c.Get("x-amz-tagging"))
		if err != nil {
			return nil, func() error { return writeError(c, fiber.StatusBadRequest, "InvalidTag", err.Error(), resource) }
		}
		req.Tags = tags
	}

	return req, nil
}
