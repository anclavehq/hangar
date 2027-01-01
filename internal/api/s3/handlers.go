package s3

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/ioutils"
	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
)

const xmlContentType = "application/xml"

const (
	maxControlXMLBody = 8 << 20
	maxSettingXMLBody = 1 << 20
	maxDeleteObjects  = 1000
	maxCompleteParts  = 10000
)

var minMultipartPartSize int64 = 5 << 20

func writeXML(c *fiber.Ctx, status int, v any) error {
	c.Set(fiber.HeaderContentType, xmlContentType)
	c.Status(status)

	if appender, ok := v.(xmlAppender); ok {
		bp := acquireXMLBuffer()
		*bp = appender.appendXML(append(*bp, xml.Header...))
		_, err := c.Write(*bp)
		releaseXMLBuffer(bp)
		return err
	}

	if _, err := c.Write([]byte(xml.Header)); err != nil {
		return err
	}

	return xml.NewEncoder(c).Encode(v)
}

func writeError(c *fiber.Ctx, status int, code, message, resource string) error {
	reqID, _ := c.Locals("s3_req_id").(string)
	if code == "InternalError" {
		log.Error().Str("req_id", reqID).Str("resource", resource).Str("detail", message).Msg("s3 internal error")
		message = "We encountered an internal error. Please try again."
	}
	return writeXML(c, status, ErrorXML{
		Code:      code,
		Message:   message,
		Resource:  resource,
		RequestID: reqID,
	})
}

// drivesUnavailable covers both halves of a write: the drives for the chunks and the metadata
// copies that record the object.
func drivesUnavailable(err error) bool {
	return object.Unavailable(err)
}

// writeObjectLookupError answers a failed object lookup: 503 when too few nodes or drives could
// answer, so clients retry instead of taking the object for deleted, and 404 otherwise.
func writeObjectLookupError(c *fiber.Ctx, err error, message, resource string) error {
	if drivesUnavailable(err) {
		return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "Not enough nodes are online to read the object.", resource)
	}
	return writeError(c, fiber.StatusNotFound, "NoSuchKey", message, resource)
}

func formatS3Time(unixMilli int64) string {
	return time.UnixMilli(unixMilli).UTC().Format("2006-01-02T15:04:05.000Z")
}

func currentKey(c *fiber.Ctx) string {
	if k, ok := c.Locals("s3_key").(*auth.S3Key); ok && k != nil {
		return k.AccessKeyID
	}
	return ""
}

func hasPerm(c *fiber.Ctx, perm string) bool {
	return policyAllows(c) || keyHasPerm(c, perm)
}

func keyHasPerm(c *fiber.Ctx, perm string) bool {
	k, ok := c.Locals("s3_key").(*auth.S3Key)
	if !ok || k == nil {
		return false
	}

	if k.HasPermission(auth.PermAdmin) {
		return true
	}

	return k.HasPermission(perm)
}

func keyAllowsBucket(c *fiber.Ctx, name string) bool {
	return policyAllows(c) || keyScopeAllows(c, name)
}

func keyScopeAllows(c *fiber.Ctx, name string) bool {
	k, ok := c.Locals("s3_key").(*auth.S3Key)
	if !ok || k == nil {
		return false
	}
	return k.AllowsBucket(name)
}

func handleListBuckets(c *fiber.Ctx) error {
	if !hasPerm(c, auth.PermRead) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/")
	}

	res, err := bucket.ListBuckets()
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/")
	}

	out := ListAllMyBucketsResult{
		Xmlns: xmlNamespace,
		Owner: Owner{ID: currentKey(c), DisplayName: currentKey(c)},
	}

	for _, b := range res.Buckets {
		if !keyAllowsBucket(c, b.Name) {
			continue
		}

		out.Buckets = append(out.Buckets, BucketEntry{
			Name:         b.Name,
			CreationDate: formatS3Time(b.CreatedAt),
		})
	}

	return writeXML(c, fiber.StatusOK, out)
}

func handleCreateBucket(c *fiber.Ctx) error {
	if c.Request().URI().QueryArgs().Has("cors") {
		return handlePutBucketCORS(c)
	}
	if c.Request().URI().QueryArgs().Has("lifecycle") {
		return handlePutBucketLifecycle(c)
	}
	if c.Request().URI().QueryArgs().Has("encryption") {
		return handlePutBucketEncryption(c)
	}
	if c.Request().URI().QueryArgs().Has("object-lock") {
		return handlePutBucketObjectLock(c)
	}
	if c.Request().URI().QueryArgs().Has("versioning") {
		return handlePutBucketVersioning(c)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handlePutBucketTagging(c)
	}
	if c.Request().URI().QueryArgs().Has("ownershipControls") {
		return handlePutBucketOwnershipControls(c)
	}
	if spec, ok := findBucketConfigurationSpec(c); ok {
		return handleBucketConfiguration(c, spec)
	}
	if c.Request().URI().QueryArgs().Has("acl") {
		return handlePutBucketACL(c)
	}
	if c.Request().URI().QueryArgs().Has("policy") {
		return handlePutBucketPolicy(c)
	}
	if c.Request().URI().QueryArgs().Has("logging") {
		return handlePutBucketLogging(c)
	}
	if c.Request().URI().QueryArgs().Has("website") {
		return handlePutBucketWebsite(c)
	}
	if c.Request().URI().QueryArgs().Has("notification") {
		return handlePutBucketNotification(c)
	}
	if c.Request().URI().QueryArgs().Has("replication") {
		return handlePutBucketReplication(c)
	}
	if c.Request().URI().QueryArgs().Has("requestPayment") {
		return handlePutBucketRequestPayment(c)
	}
	if c.Request().URI().QueryArgs().Has("publicAccessBlock") {
		return handlePutPublicAccessBlock(c)
	}
	if sub, ok := findBucketSubresource(c); ok {
		return handleUnsupportedBucketSubresource(c, sub)
	}

	name := c.Params("bucket")

	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	_, err := bucket.CreateBucket(&bucket.CreateBucketRequest{
		Name:              name,
		ObjectLockEnabled: strings.EqualFold(strings.TrimSpace(c.Get("x-amz-bucket-object-lock-enabled")), "true"),
	})
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			c.Set("Location", "/"+name)
			return sendEmptyOK(c)
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidBucketName", err.Error(), "/"+name)
	}

	c.Set("Location", "/"+name)
	return sendEmptyOK(c)
}

func handleDeleteBucket(c *fiber.Ctx) error {
	if c.Request().URI().QueryArgs().Has("cors") {
		return handleDeleteBucketCORS(c)
	}
	if c.Request().URI().QueryArgs().Has("lifecycle") {
		return handleDeleteBucketLifecycle(c)
	}
	if c.Request().URI().QueryArgs().Has("encryption") {
		return handleDeleteBucketEncryption(c)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handleDeleteBucketTagging(c)
	}
	if c.Request().URI().QueryArgs().Has("ownershipControls") {
		return handleDeleteBucketOwnershipControls(c)
	}
	if spec, ok := findBucketConfigurationSpec(c); ok {
		return handleBucketConfiguration(c, spec)
	}
	if c.Request().URI().QueryArgs().Has("policy") {
		return handleDeleteBucketPolicy(c)
	}
	if c.Request().URI().QueryArgs().Has("website") {
		return handleDeleteBucketWebsite(c)
	}
	if c.Request().URI().QueryArgs().Has("publicAccessBlock") {
		return handleDeletePublicAccessBlock(c)
	}
	if c.Request().URI().QueryArgs().Has("replication") {
		return handleDeleteBucketReplication(c)
	}
	if sub, ok := findBucketSubresource(c); ok {
		return handleUnsupportedBucketSubresource(c, sub)
	}

	name := c.Params("bucket")

	if !hasPerm(c, auth.PermDelete) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if err := bucket.DeleteBucket(&bucket.DeleteBucketRequest{Name: name}); err != nil {
		msg := err.Error()

		if strings.Contains(msg, "not found") {
			return writeError(c, fiber.StatusNotFound, "NoSuchBucket", msg, "/"+name)
		}
		if strings.Contains(msg, "not empty") {
			return writeError(c, fiber.StatusConflict, "BucketNotEmpty", msg, "/"+name)
		}

		return writeError(c, fiber.StatusInternalServerError, "InternalError", msg, "/"+name)
	}

	if err := replication.BucketDeleted(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func handleObjectGet(c *fiber.Ctx) error {
	if c.Query("uploadId") != "" {
		return handleListParts(c)
	}
	if c.Request().URI().QueryArgs().Has("retention") {
		return handleGetObjectRetention(c)
	}
	if c.Request().URI().QueryArgs().Has("legal-hold") {
		return handleGetObjectLegalHold(c)
	}
	if c.Request().URI().QueryArgs().Has("attributes") {
		return handleGetObjectAttributes(c)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handleGetObjectTagging(c)
	}
	if c.Request().URI().QueryArgs().Has("acl") {
		return handleGetObjectACL(c)
	}
	return handleGetObject(c)
}

func handleObjectPut(c *fiber.Ctx) error {
	if c.Query("uploadId") != "" && c.Query("partNumber") != "" {
		return handleUploadPart(c)
	}
	if c.Request().URI().QueryArgs().Has("retention") {
		return handlePutObjectRetention(c)
	}
	if c.Request().URI().QueryArgs().Has("legal-hold") {
		return handlePutObjectLegalHold(c)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handlePutObjectTagging(c)
	}
	if c.Request().URI().QueryArgs().Has("acl") {
		return handlePutObjectACL(c)
	}
	if key := objectKey(c); len(key) > maxObjectKeyBytes {
		return writeKeyTooLong(c, c.Params("bucket"), key)
	}
	return handlePutObject(c)
}

func handleObjectPost(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)

	if c.Request().URI().QueryArgs().Has("uploads") {
		if len(key) > maxObjectKeyBytes {
			return writeKeyTooLong(c, name, key)
		}
		return handleInitiateMultipart(c, name, key)
	}

	if uploadID := c.Query("uploadId"); uploadID != "" {
		return handleCompleteMultipart(c, name, key, uploadID)
	}

	return writeError(c, fiber.StatusNotImplemented, "NotImplemented", "unsupported object POST", c.Path())
}

const maxObjectKeyBytes = 1024

func writeKeyTooLong(c *fiber.Ctx, bucketName, key string) error {
	return writeError(c, fiber.StatusBadRequest, "KeyTooLongError", "Your key is too long", "/"+bucketName+"/"+key)
}

func handleObjectDelete(c *fiber.Ctx) error {
	if uploadID := c.Query("uploadId"); uploadID != "" {
		return handleAbortMultipart(c, uploadID)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handleDeleteObjectTagging(c)
	}
	return handleDeleteObject(c)
}

func handleInitiateMultipart(c *fiber.Ctx, bucketName, key string) error {
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, bucketName) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+key)
	}

	if _, err := bucket.GetBucket(bucketName); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+bucketName)
	}

	sseReq, sseErr := parseSSERequest(c)
	if sseErr != nil {
		if ok, r := sseErrorResponse(c, sseErr, "/"+bucketName+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", sseErr.Error(), "/"+bucketName+"/"+key)
	}

	initReq, errResp := initiateMultipartRequest(c, bucketName, key)
	if errResp != nil {
		return errResp()
	}
	initReq.SSE = sseReq

	res, err := object.InitiateMultipart(initReq)
	if err != nil {
		if ok, r := sseErrorResponse(c, err, "/"+bucketName+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	}

	echoSSEResponse(c, res.SSEResult)
	if initReq.ChecksumAlgorithm != "" {
		c.Set("x-amz-checksum-algorithm", strings.ToUpper(initReq.ChecksumAlgorithm))
	}

	return writeXML(c, fiber.StatusOK, InitiateMultipartUploadResult{
		Xmlns:    xmlNamespace,
		Bucket:   bucketName,
		Key:      key,
		UploadID: res.UploadID,
	})
}

func handleUploadPart(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")
	key := objectKey(c)

	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, bucketName) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+key)
	}

	uploadID := c.Query("uploadId")

	partNumber, err := strconv.Atoi(c.Query("partNumber"))
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "invalid partNumber", "/"+bucketName+"/"+key)
	}

	if src := c.Get("x-amz-copy-source"); src != "" {
		return handleUploadPartCopy(c, bucketName, key, uploadID, partNumber, src)
	}

	sseReq, sseErr := parseSSERequest(c)
	if sseErr != nil {
		if ok, r := sseErrorResponse(c, sseErr, "/"+bucketName+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", sseErr.Error(), "/"+bucketName+"/"+key)
	}

	partBody, partLength, bodyErr := prepareUploadBody(c)
	if bodyErr != nil {
		if ok, r := uploadBodyErrorResponse(c, bodyErr, "/"+bucketName+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", bodyErr.Error(), "/"+bucketName+"/"+key)
	}

	checksumAlgo, checksumVal := parseChecksum(c)

	res, err := object.UploadPart(&object.UploadPartRequest{
		Bucket:            bucketName,
		Key:               key,
		UploadID:          uploadID,
		PartNumber:        partNumber,
		Body:              partBody,
		SSE:               sseReq,
		ContentLength:     partLength,
		BodyMD5:           partBody.md5Digest(),
		ChecksumAlgorithm: checksumAlgo,
		ChecksumValue:     checksumVal,
	})
	if err != nil {
		switch {
		case errors.Is(err, object.ErrInvalidPartNumber):
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrMultipartNotFound):
			return writeError(c, fiber.StatusNotFound, "NoSuchUpload", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrInsufficientStorage):
			return writeError(c, fiber.StatusInsufficientStorage, "InsufficientStorage", "Insufficient storage on node", "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrServerBusy):
			return writeError(c, fiber.StatusServiceUnavailable, "SlowDown", "Please reduce your request rate.", "/"+bucketName+"/"+key)
		case drivesUnavailable(err):
			return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "Not enough drives are online to store the object.", "/"+bucketName+"/"+key)
		}
		if ok, r := uploadBodyErrorResponse(c, err, "/"+bucketName+"/"+key); ok {
			return r
		}
		if ok, r := sseErrorResponse(c, err, "/"+bucketName+"/"+key); ok {
			return r
		}

		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	}

	c.Set("ETag", res.ETag)
	echoSSEResponse(c, res.SSEResult)
	writeChecksumHeaders(c, res.ChecksumAlgorithm, res.ChecksumValue)
	return sendEmptyOK(c)
}

func handleCompleteMultipart(c *fiber.Ctx, bucketName, key, uploadID string) error {
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, bucketName) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+key)
	}

	body, err := readBoundedBody(c, maxControlXMLBody)
	if err != nil {
		return controlBodyError(c, err, "/"+bucketName+"/"+key)
	}
	if len(body) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "missing CompleteMultipartUpload body", "/"+bucketName+"/"+key)
	}

	var req CompleteMultipartUpload
	if err := xml.Unmarshal(body, &req); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+bucketName+"/"+key)
	}
	if len(req.Parts) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "no parts specified", "/"+bucketName+"/"+key)
	}
	if len(req.Parts) > maxCompleteParts {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "too many parts specified", "/"+bucketName+"/"+key)
	}

	parts := make([]int, 0, len(req.Parts))
	expectedETags := make(map[int]string, len(req.Parts))
	for _, p := range req.Parts {
		parts = append(parts, p.PartNumber)
		if p.ETag != "" {
			expectedETags[p.PartNumber] = p.ETag
		}
	}

	if tooSmall, err := firstUndersizedPart(bucketName, key, uploadID, parts); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	} else if tooSmall != 0 {
		return writeError(c, fiber.StatusBadRequest, "EntityTooSmall", fmt.Sprintf("Your proposed upload is smaller than the minimum allowed object size (part %d).", tooSmall), "/"+bucketName+"/"+key)
	}

	replica, replicaErr := replicaSource(c, bucketName)
	if replicaErr != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", replicaErr.Error(), "/"+bucketName+"/"+key)
	}

	res, err := object.CompleteMultipart(&object.CompleteMultipartRequest{
		Bucket:        bucketName,
		Key:           key,
		UploadID:      uploadID,
		Parts:         parts,
		ExpectedETags: expectedETags,
		Conditions:    writeConditions(c),
		Origin:        requestOrigin{c: c},
		Replica:       replica,
	})
	if err != nil {
		switch {
		case errors.Is(err, object.ErrPreconditionFailed):
			return writePreconditionFailed(c, "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrObjectLockHeld):
			return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrMultipartNotFound):
			return writeError(c, fiber.StatusNotFound, "NoSuchUpload", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrNoPartsToComplete):
			return writeError(c, fiber.StatusBadRequest, "InvalidPart", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrPartMissing):
			return writeError(c, fiber.StatusBadRequest, "InvalidPart", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrPartETagMismatch):
			return writeError(c, fiber.StatusBadRequest, "InvalidPart", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrInvalidPartOrder):
			return writeError(c, fiber.StatusBadRequest, "InvalidPartOrder", err.Error(), "/"+bucketName+"/"+key)
		case errors.Is(err, object.ErrCompleteQuotaFail):
			return writeError(c, fiber.StatusRequestEntityTooLarge, "EntityTooLarge", "Quota exceeded", "/"+bucketName+"/"+key)
		}

		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	}

	if res.VersionID != "" {
		c.Set("x-amz-version-id", res.VersionID)
	}
	echoSSEResponse(c, res.SSEResult)
	writeChecksumHeaders(c, res.ChecksumAlgorithm, res.ChecksumValue)

	return writeXML(c, fiber.StatusOK, CompleteMultipartUploadResult{
		Xmlns:    xmlNamespace,
		Location: "/" + bucketName + "/" + key,
		Bucket:   bucketName,
		Key:      key,
		ETag:     res.ETag,
	})
}

func firstUndersizedPart(bucketName, key, uploadID string, parts []int) (int, error) {
	if len(parts) < 2 {
		return 0, nil
	}

	header, err := storage.FindMultipartHeader(bucketName, key, uploadID)
	if errors.Is(err, storage.ErrMultipartNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find upload: %w", err)
	}

	available, err := storage.ListMultipartParts(bucketName, header.Key, uploadID)
	if err != nil {
		return 0, fmt.Errorf("list parts: %w", err)
	}

	sizes := make(map[int]int64, len(available))
	for _, p := range available {
		sizes[p.PartNumber] = p.Size
	}

	for _, n := range parts[:len(parts)-1] {
		if size, ok := sizes[n]; ok && size < minMultipartPartSize {
			return n, nil
		}
	}

	return 0, nil
}

func handleAbortMultipart(c *fiber.Ctx, uploadID string) error {
	bucketName := c.Params("bucket")
	key := objectKey(c)

	if !hasPerm(c, auth.PermDelete) || !keyAllowsBucket(c, bucketName) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+key)
	}

	if err := object.AbortMultipart(&object.AbortMultipartRequest{Bucket: bucketName, Key: key, UploadID: uploadID}); err != nil {
		if errors.Is(err, object.ErrMultipartNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchUpload", err.Error(), "/"+bucketName+"/"+key)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	}

	return c.SendStatus(fiber.StatusNoContent)
}

func handleListMultipartUploads(c *fiber.Ctx, bucketName string) error {
	headers, err := storage.ScanBucketMultiparts(bucketName)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName)
	}

	enc, ok := listEncoding(c)
	if !ok {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "invalid encoding-type", "/"+bucketName)
	}

	prefix := c.Query("prefix")
	delim := c.Query("delimiter")
	keyMarker := c.Query("key-marker")
	uploadIDMarker := c.Query("upload-id-marker")

	maxUploads, _ := strconv.Atoi(c.Query("max-uploads"))
	if maxUploads <= 0 || maxUploads > 1000 {
		maxUploads = 1000
	}

	sort.Slice(headers, func(i, j int) bool {
		if headers[i].Key != headers[j].Key {
			return headers[i].Key < headers[j].Key
		}
		return headers[i].UploadID < headers[j].UploadID
	})

	out := ListMultipartUploadsResult{
		Xmlns:          xmlNamespace,
		Bucket:         bucketName,
		KeyMarker:      encodeListValue(enc, keyMarker),
		UploadIDMarker: uploadIDMarker,
		Prefix:         encodeListValue(enc, prefix),
		Delimiter:      encodeListValue(enc, delim),
		MaxUploads:     maxUploads,
		EncodingType:   enc,
	}

	commonPrefixes := map[string]bool{}
	past := keyMarker == "" && uploadIDMarker == ""

	for _, h := range headers {
		if !past {
			if h.Key < keyMarker || (h.Key == keyMarker && h.UploadID <= uploadIDMarker) {
				continue
			}
			past = true
		}

		if prefix != "" && !strings.HasPrefix(h.Key, prefix) {
			continue
		}

		if delim != "" {
			rest := strings.TrimPrefix(h.Key, prefix)
			if idx := strings.Index(rest, delim); idx >= 0 {
				commonPrefixes[prefix+rest[:idx+len(delim)]] = true
				continue
			}
		}

		if len(out.Uploads) >= maxUploads {
			out.IsTruncated = true
			out.NextKeyMarker = out.Uploads[len(out.Uploads)-1].Key
			out.NextUploadIDMarker = out.Uploads[len(out.Uploads)-1].UploadID
			break
		}

		out.Uploads = append(out.Uploads, MultipartUploadEntry{
			Key:       encodeListValue(enc, h.Key),
			UploadID:  h.UploadID,
			Initiated: formatS3Time(h.CreatedAt),
		})
	}

	cps := make([]string, 0, len(commonPrefixes))
	for p := range commonPrefixes {
		cps = append(cps, p)
	}
	sort.Strings(cps)
	for _, p := range cps {
		out.CommonPrefixes = append(out.CommonPrefixes, CommonPrefix{Prefix: encodeListValue(enc, p)})
	}

	return writeXML(c, fiber.StatusOK, out)
}

func handleListParts(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")
	key := objectKey(c)

	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, bucketName) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+key)
	}

	uploadID := c.Query("uploadId")

	maxParts, ok := parseQueryLimit(c, "max-parts")
	if !ok {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "max-parts must be a non-negative integer", "/"+bucketName+"/"+key)
	}

	marker := 0
	if raw := c.Query("part-number-marker"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "part-number-marker must be a non-negative integer", "/"+bucketName+"/"+key)
		}
		marker = n
	}

	res, err := object.ListPartsService(bucketName, key, uploadID)
	if err != nil {
		if errors.Is(err, object.ErrMultipartNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchUpload", err.Error(), "/"+bucketName+"/"+key)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName+"/"+key)
	}

	out := ListPartsResult{
		Xmlns:            xmlNamespace,
		Bucket:           bucketName,
		Key:              key,
		UploadID:         uploadID,
		PartNumberMarker: marker,
		MaxParts:         maxParts,
	}

	for _, p := range res.Parts {
		if p.PartNumber <= marker {
			continue
		}

		if len(out.Parts) >= maxParts {
			out.IsTruncated = true
			break
		}

		out.Parts = append(out.Parts, ListPart{
			PartNumber:   p.PartNumber,
			LastModified: formatS3Time(p.UploadedAt),
			ETag:         p.ETag,
			Size:         p.Size,
		})
		out.NextPartNumberMarker = p.PartNumber
	}

	return writeXML(c, fiber.StatusOK, out)
}

func handleBucketPost(c *fiber.Ctx) error {
	if c.Request().URI().QueryArgs().Has("delete") {
		return handleDeleteObjects(c)
	}

	if ct := string(c.Request().Header.ContentType()); strings.HasPrefix(ct, "multipart/form-data") {
		return handlePostPolicy(c)
	}

	return writeError(c, fiber.StatusNotImplemented, "NotImplemented", "unsupported bucket POST", c.Path())
}

func handleDeleteObjects(c *fiber.Ctx) error {
	name := c.Params("bucket")
	keyAllowed := keyHasPerm(c, auth.PermDelete) && keyScopeAllows(c, name)

	info, err := bucket.GetBucket(name)
	if err != nil {
		if !keyAllowed {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
		}
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	access, err := newObjectAccess(c, info, currentKey(c), keyAllowed)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	if !keyAllowed && !access.hasPolicy() {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	body, err := readBoundedBody(c, maxControlXMLBody)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}
	if len(body) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty delete body", "/"+name)
	}

	var req DeleteRequest
	if err := xml.Unmarshal(body, &req); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	if len(req.Objects) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "no objects to delete", "/"+name)
	}
	if len(req.Objects) > maxDeleteObjects {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "too many keys in a single delete request", "/"+name)
	}

	bypass := bypassGovernance(c)
	out := DeleteResult{Xmlns: xmlNamespace}
	for _, obj := range req.Objects {
		if !access.allows(versionedAction("s3:DeleteObject", "s3:DeleteObjectVersion", obj.VersionID), obj.Key) {
			out.Errors = append(out.Errors, DeleteErrorObject{Key: obj.Key, Code: "AccessDenied", Message: "Access Denied"})
			continue
		}

		res, err := object.DeleteObject(&object.DeleteObjectRequest{
			Bucket:           name,
			Key:              obj.Key,
			VersionID:        obj.VersionID,
			BypassGovernance: bypass,
			IfMatch:          obj.ETag,
			Origin:           requestOrigin{c: c},
		})
		if err != nil && !errors.Is(err, object.ErrObjectNotFound) {
			out.Errors = append(out.Errors, DeleteErrorObject{
				Key:     obj.Key,
				Code:    deleteErrorCode(err),
				Message: err.Error(),
			})
			continue
		}

		if req.Quiet {
			continue
		}

		entry := DeletedObject{Key: obj.Key, VersionID: obj.VersionID}
		if res != nil {
			if res.IsDeleteMarker {
				entry.DeleteMarker = true
				entry.DeleteMarkerVersionID = res.VersionID
			} else if res.VersionID != "" {
				entry.VersionID = res.VersionID
			}
		}

		out.Deleted = append(out.Deleted, entry)
	}

	return writeXML(c, fiber.StatusOK, out)
}

func deleteErrorCode(err error) string {
	switch {
	case errors.Is(err, object.ErrObjectLockHeld):
		return "AccessDenied"
	case errors.Is(err, object.ErrPreconditionFailed):
		return "PreconditionFailed"
	case errors.Is(err, object.ErrPreconditionTargetNotFound):
		return "NoSuchKey"
	}
	return "InternalError"
}

func handleHeadBucket(c *fiber.Ctx) error {
	name := c.Params("bucket")

	if isAnonymous(c) {
		return handleAnonymousBucketRoot(c, name, serveWebsiteHead)
	}

	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return c.SendStatus(fiber.StatusForbidden)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return c.SendStatus(fiber.StatusNotFound)
	}

	region := config.S3Region()
	if region == "" {
		region = "us-east-1"
	}
	c.Set("x-amz-bucket-region", region)
	return sendEmptyOK(c)
}

func handleListObjectsV2(c *fiber.Ctx) error {
	if c.Request().URI().QueryArgs().Has("cors") {
		return handleGetBucketCORS(c)
	}
	if c.Request().URI().QueryArgs().Has("lifecycle") {
		return handleGetBucketLifecycle(c)
	}
	if c.Request().URI().QueryArgs().Has("encryption") {
		return handleGetBucketEncryption(c)
	}
	if c.Request().URI().QueryArgs().Has("object-lock") {
		return handleGetBucketObjectLock(c)
	}
	if c.Request().URI().QueryArgs().Has("versions") {
		return handleListObjectVersions(c)
	}
	if c.Request().URI().QueryArgs().Has("versioning") {
		return handleGetBucketVersioning(c)
	}
	if c.Request().URI().QueryArgs().Has("tagging") {
		return handleGetBucketTagging(c)
	}
	if c.Request().URI().QueryArgs().Has("ownershipControls") {
		return handleGetBucketOwnershipControls(c)
	}
	if spec, ok := findBucketConfigurationSpec(c); ok {
		return handleBucketConfiguration(c, spec)
	}
	if c.Request().URI().QueryArgs().Has("location") {
		return handleGetBucketLocation(c)
	}
	if c.Request().URI().QueryArgs().Has("acl") {
		return handleGetBucketACL(c)
	}
	if c.Request().URI().QueryArgs().Has("policy") {
		return handleGetBucketPolicy(c)
	}
	if c.Request().URI().QueryArgs().Has("logging") {
		return handleGetBucketLogging(c)
	}
	if c.Request().URI().QueryArgs().Has("website") {
		return handleGetBucketWebsite(c)
	}
	if c.Request().URI().QueryArgs().Has("notification") {
		return handleGetBucketNotification(c)
	}
	if c.Request().URI().QueryArgs().Has("replication") {
		return handleGetBucketReplication(c)
	}
	if c.Request().URI().QueryArgs().Has("requestPayment") {
		return handleGetBucketRequestPayment(c)
	}
	if c.Request().URI().QueryArgs().Has("policyStatus") {
		return handleGetBucketPolicyStatus(c)
	}
	if c.Request().URI().QueryArgs().Has("publicAccessBlock") {
		return handleGetPublicAccessBlock(c)
	}
	if sub, ok := findBucketSubresource(c); ok && sub != "uploads" {
		return handleUnsupportedBucketSubresource(c, sub)
	}

	name := c.Params("bucket")

	if isAnonymous(c) {
		return handleAnonymousBucketRoot(c, name, serveWebsiteGet)
	}

	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	if c.Request().URI().QueryArgs().Has("uploads") {
		return handleListMultipartUploads(c, name)
	}

	if c.Query("list-type") != "2" {
		return handleListObjectsV1(c, name)
	}

	prefix := c.Query("prefix")
	delim := c.Query("delimiter")
	contToken := c.Query("continuation-token")
	startAfter := c.Query("start-after")

	enc, encOK := listEncoding(c)
	if !encOK {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "invalid encoding-type", "/"+name)
	}

	maxKeys, ok := parseMaxKeys(c)
	if !ok {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "max-keys must be a non-negative integer", "/"+name)
	}

	out := ListBucketResultV2{
		Xmlns:             xmlNamespace,
		Name:              name,
		Prefix:            encodeListValue(enc, prefix),
		Delimiter:         encodeListValue(enc, delim),
		MaxKeys:           maxKeys,
		ContinuationToken: contToken,
		StartAfter:        encodeListValue(enc, startAfter),
		EncodingType:      enc,
	}

	if maxKeys == 0 {
		return writeXML(c, fiber.StatusOK, out)
	}

	res, err := object.ListObjectsV2(&object.ListObjectsV2Request{
		Bucket:            name,
		Prefix:            prefix,
		Delimiter:         delim,
		ContinuationToken: contToken,
		StartAfter:        startAfter,
		MaxKeys:           maxKeys,
	})
	if err != nil {
		if errors.Is(err, object.ErrInvalidContinuationToken) {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect", "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	out.IsTruncated = res.IsTruncated
	out.NextContinuationToken = res.NextContinuationToken
	out.KeyCount = res.KeyCount

	out.Contents = make([]Contents, 0, len(res.Objects))
	for _, o := range res.Objects {
		out.Contents = append(out.Contents, Contents{
			Key:          encodeListValue(enc, o.Key),
			LastModified: formatS3Time(o.CreatedAt),
			ETag:         o.ETag,
			Size:         o.Size,
			StorageClass: "STANDARD",
		})
	}

	for _, p := range res.CommonPrefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, CommonPrefix{Prefix: encodeListValue(enc, p)})
	}

	return writeXML(c, fiber.StatusOK, out)
}

func handleAnonymousBucketRoot(c *fiber.Ctx, name string, serve func(*fiber.Ctx, *bucket.BucketInfo, string, *bucket.WebsiteConfig) error) error {
	info, err := bucket.GetBucket(name)
	if err != nil {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	cfg, err := websiteConfigForRequest(c, info)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	if cfg == nil {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	return serve(c, info, "", cfg)
}

func parseMaxKeys(c *fiber.Ctx) (int, bool) {
	return parseQueryLimit(c, "max-keys")
}

func parseQueryLimit(c *fiber.Ctx, param string) (int, bool) {
	raw := c.Query(param)
	if raw == "" {
		return 1000, true
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, false
	}

	if n > 1000 {
		n = 1000
	}

	return n, true
}

var responseOverrideHeaders = map[string]string{
	"response-content-type":        "Content-Type",
	"response-content-language":    "Content-Language",
	"response-expires":             "Expires",
	"response-cache-control":       "Cache-Control",
	"response-content-disposition": "Content-Disposition",
	"response-content-encoding":    "Content-Encoding",
}

func applyResponseOverrides(c *fiber.Ctx) {
	if len(c.Request().URI().QueryString()) == 0 {
		return
	}

	for param, header := range responseOverrideHeaders {
		if v := c.Query(param); v != "" {
			c.Set(header, v)
		}
	}
}

func setObjectHeaders(c *fiber.Ctx, m *storage.Metadatas) {
	c.Set("Content-Type", m.ContentType)
	c.Set("ETag", m.ETag)
	c.Set("Last-Modified", time.UnixMilli(m.CreatedAt).UTC().Format(http.TimeFormat))
	c.Set("Accept-Ranges", "bytes")

	if m.VersionID != "" {
		c.Set("x-amz-version-id", m.VersionID)
	}
	if m.ReplicationStatus != "" {
		c.Set("x-amz-replication-status", m.ReplicationStatus)
	}

	writeSSEHeaders(c, m)
	echoObjectLockHeaders(c, m)
	writeTaggingCount(c, m.Tags)
	writeStoredObjectHeaders(c, m.ObjectHeaders)
}

func handleHeadObject(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)

	anon := isAnonymous(c)
	if !anon && (!hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name)) {
		return c.SendStatus(fiber.StatusForbidden)
	}

	info, err := bucket.GetBucket(name)
	if err != nil {
		if anon {
			return c.SendStatus(fiber.StatusForbidden)
		}
		return c.SendStatus(fiber.StatusNotFound)
	}

	if anon && !info.PubliclyReadable() && !policyAllows(c) {
		return c.SendStatus(fiber.StatusForbidden)
	}

	website, err := websiteConfigForRequest(c, info)
	if err != nil {
		return c.SendStatus(fiber.StatusInternalServerError)
	}
	if website != nil {
		return serveWebsiteHead(c, info, key, website)
	}

	versionID := c.Query("versionId")

	var m *storage.Metadatas
	if versionID != "" {
		m, err = object.GetVersionMetadata(name, key, versionID)
	} else {
		m, err = object.GetMetadata(name, key)
	}
	if err != nil {
		return c.SendStatus(fiber.StatusNotFound)
	}

	if m.IsDeleteMarker {
		c.Set("x-amz-delete-marker", "true")
		return c.SendStatus(fiber.StatusNotFound)
	}

	return sendObjectHead(c, info, m)
}

func sendObjectHead(c *fiber.Ctx, info *bucket.BucketInfo, m *storage.Metadatas) error {
	if st := checkConditionalRead(c, m); st != 0 {
		return c.SendStatus(st)
	}

	if m.SSEAlgorithm == object.SSEAlgoC {
		sseReq, sseErr := parseSSERequest(c)
		if sseErr != nil || sseReq == nil || sseReq.Algorithm != object.SSEAlgoC {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		if sseReq.CustomerKeyMD5 != m.SSECustomerKeyMD5 {
			return c.SendStatus(fiber.StatusBadRequest)
		}
	}

	span, spanErr := resolveObjectSpan(m, c.Query("partNumber"), c.Get("Range"))
	if spanErr != nil {
		if spanErr.contentRange != "" {
			c.Set("Content-Range", spanErr.contentRange)
		}
		return c.SendStatus(spanErr.status)
	}

	setObjectHeaders(c, m)
	setCacheControl(c, info.PubliclyReadable(), m.CacheControl)
	applyResponseOverrides(c)

	if span.partsCount > 0 {
		c.Set("x-amz-mp-parts-count", strconv.Itoa(span.partsCount))
	}
	writeObjectChecksumHeaders(c, m.ChecksumAlgorithm, m.ChecksumValue, span.partial)

	if !span.partial {
		c.Status(fiber.StatusOK)
		c.Response().Header.SetContentLength(int(m.Size))
		return nil
	}

	c.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", span.start, span.end, m.Size))
	c.Status(fiber.StatusPartialContent)
	c.Response().Header.SetContentLength(int(span.end - span.start + 1))

	return nil
}

func handleGetObject(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)

	anon := isAnonymous(c)
	if !anon && (!hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name)) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}

	info, bErr := bucket.GetBucket(name)
	if bErr != nil {
		if anon {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
		}
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", bErr.Error(), "/"+name)
	}

	if anon && !info.PubliclyReadable() && !policyAllows(c) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}

	website, wErr := websiteConfigForRequest(c, info)
	if wErr != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", wErr.Error(), "/"+name+"/"+key)
	}
	if website != nil {
		return serveWebsiteGet(c, info, key, website)
	}

	versionID := c.Query("versionId")

	var m *storage.Metadatas
	var err error
	if versionID != "" {
		m, err = object.GetVersionMetadata(name, key, versionID)
	} else {
		m, err = object.GetMetadata(name, key)
	}
	if err != nil {
		return writeObjectLookupError(c, err, err.Error(), "/"+name+"/"+key)
	}

	if m.IsDeleteMarker {
		c.Set("x-amz-delete-marker", "true")
		return writeError(c, fiber.StatusNotFound, "NoSuchKey", "object not found", "/"+name+"/"+key)
	}

	return sendObject(c, info, key, m)
}

func sendObject(c *fiber.Ctx, info *bucket.BucketInfo, key string, m *storage.Metadatas) error {
	name := info.Name

	if st := checkConditionalRead(c, m); st != 0 {
		if st == fiber.StatusPreconditionFailed {
			return writeError(c, st, "PreconditionFailed", "At least one of the preconditions you specified did not hold", "/"+name+"/"+key)
		}
		return c.SendStatus(st)
	}

	sseReq, sseParseErr := parseSSERequest(c)
	if sseParseErr != nil {
		if ok, r := sseErrorResponse(c, sseParseErr, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", sseParseErr.Error(), "/"+name+"/"+key)
	}

	setObjectHeaders(c, m)
	setCacheControl(c, info.PubliclyReadable(), m.CacheControl)
	applyResponseOverrides(c)

	span, spanErr := resolveObjectSpan(m, c.Query("partNumber"), c.Get("Range"))
	if spanErr != nil {
		if spanErr.contentRange != "" {
			c.Set("Content-Range", spanErr.contentRange)
		}
		return writeError(c, spanErr.status, spanErr.code, spanErr.message, "/"+name+"/"+key)
	}

	if span.partsCount > 0 {
		c.Set("x-amz-mp-parts-count", strconv.Itoa(span.partsCount))
	}
	writeObjectChecksumHeaders(c, m.ChecksumAlgorithm, m.ChecksumValue, span.partial)

	if !span.partial {
		return serveFullObject(c, name, key, m, sseReq)
	}

	return serveByteRange(c, name, key, m, sseReq, span.start, span.end)
}

type objectSpan struct {
	start      int64
	end        int64
	partial    bool
	partsCount int
}

type objectSpanError struct {
	status       int
	code         string
	message      string
	contentRange string
}

func resolveObjectSpan(m *storage.Metadatas, partNumber, rangeHeader string) (objectSpan, *objectSpanError) {
	if partNumber != "" {
		return resolvePartSpan(m, partNumber)
	}

	if rangeHeader == "" {
		return objectSpan{}, nil
	}

	start, end, err := parseRange(rangeHeader, m.Size)
	switch {
	case errors.Is(err, errRangeInvalid):
		return objectSpan{}, nil
	case err != nil:
		return objectSpan{}, &objectSpanError{
			status:       fiber.StatusRequestedRangeNotSatisfiable,
			code:         "InvalidRange",
			message:      "The requested range is not satisfiable",
			contentRange: fmt.Sprintf("bytes */%d", m.Size),
		}
	}

	return objectSpan{start: start, end: end, partial: true}, nil
}

func resolvePartSpan(m *storage.Metadatas, partNumber string) (objectSpan, *objectSpanError) {
	partNum, err := strconv.Atoi(partNumber)
	if err != nil || partNum < 1 {
		return objectSpan{}, &objectSpanError{status: fiber.StatusBadRequest, code: "InvalidPartNumber", message: "invalid part number"}
	}

	partCount := len(m.PartSizes)
	if partCount == 0 {
		if partNum != 1 {
			return objectSpan{}, &objectSpanError{status: fiber.StatusRequestedRangeNotSatisfiable, code: "InvalidPartNumber", message: "object has a single part"}
		}
		return objectSpan{partsCount: 1}, nil
	}

	if partNum > partCount {
		return objectSpan{}, &objectSpanError{status: fiber.StatusRequestedRangeNotSatisfiable, code: "InvalidPartNumber", message: "part number out of range"}
	}

	var start int64
	for i := 0; i < partNum-1; i++ {
		start += m.PartSizes[i]
	}

	return objectSpan{start: start, end: start + m.PartSizes[partNum-1] - 1, partial: true, partsCount: partCount}, nil
}

func serveFullObject(c *fiber.Ctx, name, key string, m *storage.Metadatas, sseReq *object.SSERequest) error {
	reader, err := object.NewChunkReaderAtWithSSE(m, 0, sseReq)
	if err != nil {
		if ok, r := sseErrorResponse(c, err, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name+"/"+key)
	}

	inline, err := reader.ViewInline(func(plain []byte) error {
		if int64(len(plain)) != m.Size {
			return fmt.Errorf("inline payload of %s/%s holds %d bytes, metadata expects %d", name, key, len(plain), m.Size)
		}
		c.Response().SetBody(plain)
		return nil
	})
	if !inline {
		return c.SendStream(ioutils.NewCancelableResponse(c.Context(), reader, c.Context().Conn()), int(m.Size))
	}
	if err != nil {
		if ok, r := sseErrorResponse(c, err, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name+"/"+key)
	}
	return nil
}

func serveByteRange(c *fiber.Ctx, name, key string, m *storage.Metadatas, sseReq *object.SSERequest, start, end int64) error {
	pos := object.LocateChunk(m, start, int64(config.ChunkSize()))

	cr, crErr := object.NewChunkReaderAtWithSSE(m, pos.Index, sseReq)
	if crErr != nil {
		if ok, r := sseErrorResponse(c, crErr, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", crErr.Error(), "/"+name+"/"+key)
	}
	if err := cr.SkipBytes(pos.Offset); err != nil {
		_ = cr.Close()
		return writeError(c, fiber.StatusInternalServerError, "InternalError", "seek failed", "/"+name+"/"+key)
	}

	length := end - start + 1
	limited := io.LimitReader(cr, length)

	c.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, m.Size))
	c.Status(fiber.StatusPartialContent)

	ctx := c.Context()
	return c.SendStream(ioutils.NewCancelableResponse(ctx, readCloserWrap(limited, cr), ctx.Conn()), int(length))
}

func handlePutObject(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)

	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	if src := c.Get("x-amz-copy-source"); src != "" {
		return handleCopyObject(c, name, key, src)
	}

	if st := checkConditionalWrite(c, name, key, object.GetMetadata); st != 0 {
		return writePreconditionFailed(c, "/"+name+"/"+key)
	}

	sseReq, sseErr := parseSSERequest(c)
	if sseErr != nil {
		if ok, r := sseErrorResponse(c, sseErr, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", sseErr.Error(), "/"+name+"/"+key)
	}

	retention, legalHold, lockResp := objectLockFields(c, name, key)
	if lockResp != nil {
		return lockResp()
	}

	headers, headersErr := objectHeadersFromRequest(c)
	if headersErr != nil {
		return objectHeadersErrorResponse(c, headersErr, "/"+name+"/"+key)
	}

	bodyStream, contentLength, bodyErr := prepareUploadBody(c)
	if bodyErr != nil {
		if ok, r := uploadBodyErrorResponse(c, bodyErr, "/"+name+"/"+key); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", bodyErr.Error(), "/"+name+"/"+key)
	}

	checksumAlgo, checksumVal := parseChecksum(c)

	tags, tagErr := parseTaggingHeader(c.Get("x-amz-tagging"))
	if tagErr != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidTag", tagErr.Error(), "/"+name+"/"+key)
	}

	replica, replicaErr := replicaSource(c, name)
	if replicaErr != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", replicaErr.Error(), "/"+name+"/"+key)
	}

	putReq := &object.PutObjectRequest{
		Bucket:              name,
		Key:                 key,
		Body:                bodyStream,
		ContentLength:       contentLength,
		ContentType:         string(c.Request().Header.ContentType()),
		SSE:                 sseReq,
		BodyMD5:             bodyStream.md5Digest(),
		ChecksumAlgorithm:   checksumAlgo,
		ChecksumValue:       checksumVal,
		ObjectLockLegalHold: legalHold,
		Tags:                tags,
		Headers:             headers,
		Conditions:          writeConditions(c),
		DeferObjectHash:     true,
		Ctx:                 c.UserContext(),
		Origin:              requestOrigin{c: c},
		Replica:             replica,
	}
	if retention != nil {
		putReq.ObjectLockMode = retention.Mode
		putReq.ObjectLockRetainUntilMilli = retention.RetainUntilMilli
	}

	res, err := object.PutObject(putReq)
	if err != nil {
		if errors.Is(err, object.ErrPreconditionFailed) {
			return writePreconditionFailed(c, "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrQuotaExceeded) {
			return writeError(c, fiber.StatusRequestEntityTooLarge, "EntityTooLarge", "Quota exceeded", "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrInsufficientStorage) {
			return writeError(c, fiber.StatusInsufficientStorage, "InsufficientStorage", "Insufficient storage on node", "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrServerBusy) {
			return writeError(c, fiber.StatusServiceUnavailable, "SlowDown", "Please reduce your request rate.", "/"+name+"/"+key)
		}
		if drivesUnavailable(err) {
			return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "Not enough drives are online to store the object.", "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrLengthRequired) {
			return writeError(c, fiber.StatusLengthRequired, "MissingContentLength", "Content-Length required", "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrObjectLockHeld) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), "/"+name+"/"+key)
		}
		if ok, r := uploadBodyErrorResponse(c, err, "/"+name+"/"+key); ok {
			return r
		}
		if ok, r := sseErrorResponse(c, err, "/"+name+"/"+key); ok {
			return r
		}

		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name+"/"+key)
	}

	c.Set("ETag", res.ETag)
	if res.VersionID != "" {
		c.Set("x-amz-version-id", res.VersionID)
	}
	echoSSEResponse(c, res.SSEResult)
	writeChecksumHeaders(c, res.ChecksumAlgorithm, res.ChecksumValue)

	return sendEmptyOK(c)
}

func handleCopyObject(c *fiber.Ctx, dstBucket, dstKey, source string) error {
	srcBucket, srcKey, srcVersion, err := parseCopySource(source)
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+dstBucket+"/"+dstKey)
	}

	allowed, err := copySourceAllowed(c, srcBucket, srcKey, srcVersion)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+srcBucket+"/"+srcKey)
	}
	if !allowed {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied to source bucket", "/"+srcBucket+"/"+srcKey)
	}

	copyReq, errResp := copyObjectRequest(c, dstBucket, dstKey)
	if errResp != nil {
		return errResp()
	}
	copyReq.SrcBucket = srcBucket
	copyReq.SrcKey = srcKey
	copyReq.SrcVersion = srcVersion

	srcSSE, srcErr := parseCopySourceSSERequest(c)
	if srcErr != nil {
		if ok, r := sseErrorResponse(c, srcErr, "/"+srcBucket+"/"+srcKey); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", srcErr.Error(), "/"+srcBucket+"/"+srcKey)
	}

	dstSSE, dstErr := parseSSERequest(c)
	if dstErr != nil {
		if ok, r := sseErrorResponse(c, dstErr, "/"+dstBucket+"/"+dstKey); ok {
			return r
		}
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", dstErr.Error(), "/"+dstBucket+"/"+dstKey)
	}
	copyReq.SrcSSE = srcSSE
	copyReq.DstSSE = dstSSE
	copyReq.Origin = requestOrigin{c: c}

	res, err := object.CopyObject(copyReq)
	if err != nil {
		if errors.Is(err, object.ErrCopyPreconditionFailed) {
			return writePreconditionFailed(c, "/"+srcBucket+"/"+srcKey)
		}
		if errors.Is(err, object.ErrPreconditionFailed) {
			return writePreconditionFailed(c, "/"+dstBucket+"/"+dstKey)
		}
		if errors.Is(err, object.ErrObjectLockHeld) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), "/"+dstBucket+"/"+dstKey)
		}
		if errors.Is(err, object.ErrCopySourceNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchKey", err.Error(), "/"+srcBucket+"/"+srcKey)
		}
		if errors.Is(err, object.ErrQuotaExceeded) {
			return writeError(c, fiber.StatusRequestEntityTooLarge, "EntityTooLarge", "Quota exceeded", "/"+dstBucket+"/"+dstKey)
		}
		if errors.Is(err, object.ErrInsufficientStorage) {
			return writeError(c, fiber.StatusInsufficientStorage, "InsufficientStorage", "Insufficient storage on node", "/"+dstBucket+"/"+dstKey)
		}
		if errors.Is(err, object.ErrServerBusy) {
			return writeError(c, fiber.StatusServiceUnavailable, "SlowDown", "Please reduce your request rate.", "/"+dstBucket+"/"+dstKey)
		}
		if drivesUnavailable(err) {
			return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "Not enough drives are online to store the object.", "/"+dstBucket+"/"+dstKey)
		}
		if ok, r := sseErrorResponse(c, err, "/"+dstBucket+"/"+dstKey); ok {
			return r
		}

		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+dstBucket+"/"+dstKey)
	}

	if res.VersionID != "" {
		c.Set("x-amz-version-id", res.VersionID)
	}
	echoSSEResponse(c, res.SSEResult)
	writeChecksumHeaders(c, res.ChecksumAlgorithm, res.ChecksumValue)

	return writeXML(c, fiber.StatusOK, CopyObjectResult{
		ETag:         res.ETag,
		LastModified: formatS3Time(res.CreatedAt),
	})
}

func parseCopySource(src string) (bucket, key, version string, err error) {
	s := strings.TrimPrefix(src, "/")

	if idx := strings.IndexByte(s, '?'); idx >= 0 {
		q := s[idx+1:]
		s = s[:idx]

		for _, kv := range strings.Split(q, "&") {
			if rest, ok := strings.CutPrefix(kv, "versionId="); ok {
				version = rest
			}
		}
	}

	slash := strings.IndexByte(s, '/')
	if slash <= 0 || slash == len(s)-1 {
		return "", "", "", fmt.Errorf("invalid copy source: %q", src)
	}

	bucket = s[:slash]
	rawKey := s[slash+1:]

	decoded, decErr := url.PathUnescape(rawKey)
	if decErr != nil {
		return "", "", "", fmt.Errorf("invalid copy source key: %w", decErr)
	}

	key = decoded
	return
}

func handleDeleteObject(c *fiber.Ctx) error {
	name := c.Params("bucket")
	key := objectKey(c)

	if !hasPerm(c, auth.PermDelete) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name+"/"+key)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	versionID := c.Query("versionId")

	replica, replicaErr := replicaSource(c, name)
	if replicaErr != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", replicaErr.Error(), "/"+name+"/"+key)
	}

	res, err := object.DeleteObject(&object.DeleteObjectRequest{
		Bucket:           name,
		Key:              key,
		VersionID:        versionID,
		BypassGovernance: bypassGovernance(c),
		IfMatch:          c.Get("If-Match"),
		Origin:           requestOrigin{c: c},
		Replica:          replica,
	})
	if err != nil {
		if errors.Is(err, object.ErrObjectNotFound) {
			return c.SendStatus(fiber.StatusNoContent)
		}
		if errors.Is(err, object.ErrPreconditionFailed) {
			return writePreconditionFailed(c, "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrPreconditionTargetNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchKey", "The specified key does not exist.", "/"+name+"/"+key)
		}
		if errors.Is(err, object.ErrObjectLockHeld) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), "/"+name+"/"+key)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name+"/"+key)
	}

	if res != nil && res.VersionID != "" {
		c.Set("x-amz-version-id", res.VersionID)
	}
	if res != nil && res.IsDeleteMarker {
		c.Set("x-amz-delete-marker", "true")
	}

	return c.SendStatus(fiber.StatusNoContent)
}

var (
	errRangeInvalid        = errors.New("invalid range header")
	errRangeNotSatisfiable = errors.New("range not satisfiable")
)

func parseRange(h string, size int64) (int64, int64, error) {
	spec, ok := strings.CutPrefix(h, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, 0, errRangeInvalid
	}

	startStr, endStr, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, errRangeInvalid
	}

	startStr = strings.TrimSpace(startStr)
	endStr = strings.TrimSpace(endStr)

	if startStr == "" {
		return parseSuffixRange(endStr, size)
	}

	start, err := parseRangeBound(startStr)
	if err != nil {
		return 0, 0, err
	}

	end := size - 1
	if endStr != "" {
		end, err = parseRangeBound(endStr)
		if err != nil {
			return 0, 0, err
		}
		if end < start {
			return 0, 0, errRangeInvalid
		}
	}

	if start >= size {
		return 0, 0, errRangeNotSatisfiable
	}

	if end >= size {
		end = size - 1
	}

	return start, end, nil
}

func parseSuffixRange(suffixStr string, size int64) (int64, int64, error) {
	suffix, err := parseRangeBound(suffixStr)
	if err != nil {
		return 0, 0, err
	}

	if suffix == 0 || size == 0 {
		return 0, 0, errRangeNotSatisfiable
	}

	if suffix > size {
		suffix = size
	}

	return size - suffix, size - 1, nil
}

func parseRangeBound(s string) (int64, error) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, errRangeInvalid
	}

	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, errRangeInvalid
	}

	return n, nil
}

func readCloserWrap(r io.Reader, c io.Closer) io.ReadCloser {
	return &rcWrap{r: r, c: c}
}

type rcWrap struct {
	r io.Reader
	c io.Closer
}

func (w *rcWrap) Read(p []byte) (int, error) { return w.r.Read(p) }
func (w *rcWrap) Close() error               { return w.c.Close() }
