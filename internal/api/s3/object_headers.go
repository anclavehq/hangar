package s3

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/storage"
)

const (
	userMetadataPrefix   = "x-amz-meta-"
	awsChunkedEncoding   = "aws-chunked"
	maxUserMetadataBytes = 2 << 10

	defaultPublicCacheControl = "public, max-age=3600"
	privateCacheControl       = "private, no-store"
)

var errMetadataTooLarge = errors.New("your metadata headers exceed the maximum allowed metadata size")

var (
	userMetadataPrefixBytes = []byte(userMetadataPrefix)
	cacheControlBytes       = []byte(fiber.HeaderCacheControl)
	contentDispositionBytes = []byte(fiber.HeaderContentDisposition)
	contentEncodingBytes    = []byte(fiber.HeaderContentEncoding)
	contentLanguageBytes    = []byte(fiber.HeaderContentLanguage)
	expiresBytes            = []byte(fiber.HeaderExpires)
)

func objectHeadersFromRequest(c *fiber.Ctx) (storage.ObjectHeaders, error) {
	var h storage.ObjectHeaders
	var rawContentEncoding string

	for k, v := range c.Request().Header.All() {
		switch {
		case len(k) > len(userMetadataPrefixBytes) && bytes.EqualFold(k[:len(userMetadataPrefixBytes)], userMetadataPrefixBytes):
			if h.UserMetadata == nil {
				h.UserMetadata = map[string]string{}
			}
			h.UserMetadata[strings.ToLower(string(k[len(userMetadataPrefixBytes):]))] = string(v)
		case bytes.EqualFold(k, cacheControlBytes):
			h.CacheControl = string(v)
		case bytes.EqualFold(k, contentDispositionBytes):
			h.ContentDisposition = string(v)
		case bytes.EqualFold(k, contentEncodingBytes):
			rawContentEncoding = string(v)
		case bytes.EqualFold(k, contentLanguageBytes):
			h.ContentLanguage = string(v)
		case bytes.EqualFold(k, expiresBytes):
			h.Expires = string(v)
		}
	}

	h.ContentEncoding = storedContentEncoding(rawContentEncoding)

	if err := checkUserMetadataSize(h.UserMetadata); err != nil {
		return storage.ObjectHeaders{}, err
	}
	return h, nil
}

func objectHeadersFromForm(form map[string][]string) (storage.ObjectHeaders, error) {
	fields := make(map[string]string, len(form))
	for k, v := range form {
		if len(v) > 0 {
			fields[strings.ToLower(k)] = v[0]
		}
	}
	return objectHeadersFromFields(fields)
}

func objectHeadersFromFields(fields map[string]string) (storage.ObjectHeaders, error) {
	h := storage.ObjectHeaders{
		CacheControl:       fields["cache-control"],
		ContentDisposition: fields["content-disposition"],
		ContentEncoding:    storedContentEncoding(fields["content-encoding"]),
		ContentLanguage:    fields["content-language"],
		Expires:            fields["expires"],
	}

	for k, v := range fields {
		name, ok := strings.CutPrefix(k, userMetadataPrefix)
		if !ok || name == "" {
			continue
		}
		if h.UserMetadata == nil {
			h.UserMetadata = map[string]string{}
		}
		h.UserMetadata[name] = v
	}

	if err := checkUserMetadataSize(h.UserMetadata); err != nil {
		return storage.ObjectHeaders{}, err
	}
	return h, nil
}

func checkUserMetadataSize(metadata map[string]string) error {
	size := 0
	for name, v := range metadata {
		size += len(name) + len(v)
	}

	if size > maxUserMetadataBytes {
		return fmt.Errorf("%w: %d bytes, limit %d", errMetadataTooLarge, size, maxUserMetadataBytes)
	}
	return nil
}

func storedContentEncoding(raw string) string {
	var kept []string
	for token := range strings.SplitSeq(raw, ",") {
		token = strings.TrimSpace(token)
		if token == "" || strings.EqualFold(token, awsChunkedEncoding) {
			continue
		}
		kept = append(kept, token)
	}

	return strings.Join(kept, ",")
}

func writeStoredObjectHeaders(c *fiber.Ctx, h storage.ObjectHeaders) {
	setIfPresent(c, fiber.HeaderContentDisposition, h.ContentDisposition)
	setIfPresent(c, fiber.HeaderContentEncoding, h.ContentEncoding)
	setIfPresent(c, fiber.HeaderContentLanguage, h.ContentLanguage)
	setIfPresent(c, fiber.HeaderExpires, h.Expires)

	for k, v := range h.UserMetadata {
		c.Set(userMetadataPrefix+k, v)
	}
}

func setIfPresent(c *fiber.Ctx, name, value string) {
	if value != "" {
		c.Set(name, value)
	}
}

func setCacheControl(c *fiber.Ctx, public bool, stored string) {
	switch {
	case !public:
		c.Set(fiber.HeaderCacheControl, privateCacheControl)
	case stored != "":
		c.Set(fiber.HeaderCacheControl, stored)
	default:
		c.Set(fiber.HeaderCacheControl, defaultPublicCacheControl)
	}
}

func metadataTooLargeResponse(c *fiber.Ctx, err error, resource string) error {
	return writeError(c, fiber.StatusBadRequest, "MetadataTooLarge", err.Error(), resource)
}
