package s3

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/gofiber/fiber/v2"
)

const (
	hdrSSEAlgorithm   = "x-amz-server-side-encryption"
	hdrSSECAlgorithm  = "x-amz-server-side-encryption-customer-algorithm"
	hdrSSECKey        = "x-amz-server-side-encryption-customer-key"
	hdrSSECKeyMD5     = "x-amz-server-side-encryption-customer-key-md5"
	hdrCopySrcCAlgo   = "x-amz-copy-source-server-side-encryption-customer-algorithm"
	hdrCopySrcCKey    = "x-amz-copy-source-server-side-encryption-customer-key"
	hdrCopySrcCKeyMD5 = "x-amz-copy-source-server-side-encryption-customer-key-md5"
	hdrSSEKMSKeyID    = "x-amz-server-side-encryption-aws-kms-key-id"
	hdrSSEContext     = "x-amz-server-side-encryption-context"
	hdrSSEBucketKey   = "x-amz-server-side-encryption-bucket-key-enabled"
)

type fieldLookup func(name string) string

func requestHeaderLookup(c *fiber.Ctx) fieldLookup {
	return func(name string) string { return c.Get(name) }
}

func parseSSERequest(c *fiber.Ctx) (*object.SSERequest, error) {
	return parseSSEFields(requestHeaderLookup(c))
}

func parseSSEFields(get fieldLookup) (*object.SSERequest, error) {
	switch get(hdrSSEAlgorithm) {
	case "":
		return parseSSECFields(get)
	case object.SSEAlgoS3:
		if get(hdrSSEKMSKeyID) != "" || get(hdrSSEContext) != "" {
			return nil, object.ErrSSEAlgorithmInvalid
		}
		return &object.SSERequest{Algorithm: object.SSEAlgoS3}, nil
	case object.SSEAlgoKMS:
		return parseKMSFields(get)
	}

	return nil, object.ErrSSEAlgorithmInvalid
}

func parseSSECFields(get fieldLookup) (*object.SSERequest, error) {
	if get(hdrSSECAlgorithm) == "" && get(hdrSSECKey) == "" && get(hdrSSECKeyMD5) == "" {
		return nil, nil
	}

	if get(hdrSSECAlgorithm) != "AES256" {
		return nil, object.ErrSSEAlgorithmInvalid
	}

	key, md5, err := object.ParseCustomerKey(get(hdrSSECKey), get(hdrSSECKeyMD5))
	if err != nil {
		return nil, err
	}

	return &object.SSERequest{Algorithm: object.SSEAlgoC, CustomerKey: key, CustomerKeyMD5: md5}, nil
}

func parseKMSFields(get fieldLookup) (*object.SSERequest, error) {
	req := &object.SSERequest{Algorithm: object.SSEAlgoKMS}

	if ref := get(hdrSSEKMSKeyID); ref != "" {
		id, err := sse.ParseKMSKeyReference(ref)
		if err != nil {
			return nil, err
		}
		req.KMSKeyID = id
	}

	if raw := get(hdrSSEContext); raw != "" {
		if err := validateEncryptionContext(raw); err != nil {
			return nil, err
		}
		req.Context = raw
	}

	if raw := get(hdrSSEBucketKey); raw != "" {
		enabled, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, object.ErrSSEAlgorithmInvalid
		}
		req.BucketKeyEnabled = enabled
	}

	return req, nil
}

func validateEncryptionContext(raw string) error {
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return object.ErrSSEContextInvalid
	}

	var pairs map[string]string
	if err := json.Unmarshal(decoded, &pairs); err != nil {
		return object.ErrSSEContextInvalid
	}
	return nil
}

func parseCopySourceSSERequest(c *fiber.Ctx) (*object.SSERequest, error) {
	if c.Get(hdrCopySrcCAlgo) == "" && c.Get(hdrCopySrcCKey) == "" && c.Get(hdrCopySrcCKeyMD5) == "" {
		return nil, nil
	}

	if c.Get(hdrCopySrcCAlgo) != "AES256" {
		return nil, object.ErrSSEAlgorithmInvalid
	}

	key, md5, err := object.ParseCustomerKey(c.Get(hdrCopySrcCKey), c.Get(hdrCopySrcCKeyMD5))
	if err != nil {
		return nil, err
	}

	return &object.SSERequest{Algorithm: object.SSEAlgoC, CustomerKey: key, CustomerKeyMD5: md5}, nil
}

func echoSSEResponse(c *fiber.Ctx, res object.SSEResult) {
	switch res.SSEAlgorithm {
	case object.SSEAlgoS3:
		c.Set(hdrSSEAlgorithm, "AES256")
	case object.SSEAlgoC:
		c.Set(hdrSSECAlgorithm, "AES256")
		c.Set(hdrSSECKeyMD5, res.SSECustomerMD5)
	case object.SSEAlgoKMS:
		echoKMSResponse(c, res)
	}
}

func echoKMSResponse(c *fiber.Ctx, res object.SSEResult) {
	c.Set(hdrSSEAlgorithm, object.SSEAlgoKMS)
	c.Set(hdrSSEKMSKeyID, res.SSEKMSKeyID)

	if res.SSEContext != "" {
		c.Set(hdrSSEContext, res.SSEContext)
	}
	if res.SSEBucketKeyEnabled {
		c.Set(hdrSSEBucketKey, "true")
	}
}

func writeSSEHeaders(c *fiber.Ctx, m *storage.Metadatas) {
	echoSSEResponse(c, object.SSEResultOf(m))
}

func sseErrorResponse(c *fiber.Ctx, err error, resource string) (bool, error) {
	switch {
	case errors.Is(err, object.ErrSSEMasterKeyMissing):
		return true, writeError(c, fiber.StatusServiceUnavailable, "ServerSideEncryptionConfigurationNotFoundError", err.Error(), resource)
	case errors.Is(err, object.ErrSSEKMSUnavailable):
		return true, writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "The KMS is unreachable; retry later", resource)
	case errors.Is(err, object.ErrSSEDataKeyMismatch):
		return true, writeError(c, fiber.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.", resource)
	case errors.Is(err, object.ErrSSECustomerKeyRequired),
		errors.Is(err, object.ErrSSECustomerOnUnencrypted),
		errors.Is(err, object.ErrSSECustomerForS3Object):
		return true, writeError(c, fiber.StatusBadRequest, "InvalidRequest", err.Error(), resource)
	case errors.Is(err, object.ErrSSEKMSKeyNotFound):
		return true, writeError(c, fiber.StatusBadRequest, "KMS.NotFoundException", err.Error(), resource)
	case errors.Is(err, object.ErrSSEKMSKeyDisabled):
		return true, writeError(c, fiber.StatusBadRequest, "KMS.DisabledException", err.Error(), resource)
	case errors.Is(err, object.ErrSSECustomerKeyInvalid),
		errors.Is(err, object.ErrSSECustomerKeyMD5Mismatch),
		errors.Is(err, object.ErrSSEAlgorithmInvalid),
		errors.Is(err, object.ErrSSEKMSKeyIDInvalid),
		errors.Is(err, object.ErrSSEContextInvalid):
		return true, writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), resource)
	}
	return false, nil
}
