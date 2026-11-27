package s3

import (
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

func objectHeadersFromRequest(c *fiber.Ctx) (storage.ObjectHeaders, error) {
	fields := map[string]string{}
	c.Request().Header.VisitAll(func(k, v []byte) {
		fields[strings.ToLower(string(k))] = string(v)
	})
	return objectHeadersFromFields(fields)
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

	size := 0
	for k, v := range fields {
		name, ok := strings.CutPrefix(k, userMetadataPrefix)
		if !ok || name == "" {
			continue
		}
		if h.UserMetadata == nil {
			h.UserMetadata = map[string]string{}
		}
		h.UserMetadata[name] = v
		size += len(name) + len(v)
	}

	if size > maxUserMetadataBytes {
		return storage.ObjectHeaders{}, fmt.Errorf("%w: %d bytes, limit %d", errMetadataTooLarge, size, maxUserMetadataBytes)
	}
	return h, nil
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
	stored := map[string]string{
		fiber.HeaderContentDisposition: h.ContentDisposition,
		fiber.HeaderContentEncoding:    h.ContentEncoding,
		fiber.HeaderContentLanguage:    h.ContentLanguage,
		fiber.HeaderExpires:            h.Expires,
	}
	for name, v := range stored {
		if v != "" {
			c.Set(name, v)
		}
	}

	for k, v := range h.UserMetadata {
		c.Set(userMetadataPrefix+k, v)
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
