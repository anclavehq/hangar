package s3

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/pkg/crc64nvme"
)

var checksumAlgorithms = []string{"crc32", "crc32c", "sha1", "sha256", "crc64nvme"}

var (
	ErrChecksumMismatch       = errors.New("payload checksum does not match the provided value")
	ErrInvalidChecksumHeader  = errors.New("invalid checksum header")
	ErrChecksumTrailerMissing = errors.New("declared checksum trailer missing from payload")
)

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

var checksumDigestSizes = map[string]int{
	"crc32":     crc32.Size,
	"crc32c":    crc32.Size,
	"crc64nvme": crc64nvme.Size,
	"sha1":      sha1.Size,
	"sha256":    sha256.Size,
}

func newChecksumHash(algo string) hash.Hash {
	switch algo {
	case "crc32":
		return crc32.NewIEEE()
	case "crc32c":
		return crc32.New(crc32cTable)
	case "crc64nvme":
		return crc64nvme.New()
	case "sha1":
		return sha1.New()
	case "sha256":
		return sha256.New()
	}
	return nil
}

func validChecksumValue(algo, value string) bool {
	raw, err := base64.StdEncoding.DecodeString(value)
	return err == nil && len(raw) == checksumDigestSizes[algo]
}

func parseChecksum(c *fiber.Ctx) (algo, value string) {
	for _, a := range checksumAlgorithms {
		if v := strings.TrimSpace(c.Get("x-amz-checksum-" + a)); v != "" {
			return a, v
		}
	}

	if hint := strings.ToLower(strings.TrimSpace(c.Get("x-amz-sdk-checksum-algorithm"))); hint != "" {
		return hint, ""
	}

	return "", ""
}

func validateChecksumHeaders(c *fiber.Ctx) error {
	found := 0
	for _, a := range checksumAlgorithms {
		v := strings.TrimSpace(c.Get("x-amz-checksum-" + a))
		if v == "" {
			continue
		}

		found++
		if !validChecksumValue(a, v) {
			return fmt.Errorf("%w: value for x-amz-checksum-%s header is invalid", ErrInvalidChecksumHeader, a)
		}
	}

	if found > 1 {
		return fmt.Errorf("%w: expecting a single x-amz-checksum- header", ErrInvalidChecksumHeader)
	}

	return nil
}

func declaredTrailerChecksum(c *fiber.Ctx) (string, error) {
	for _, name := range strings.Split(c.Get("x-amz-trailer"), ",") {
		algo, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(name)), "x-amz-checksum-")
		if !ok {
			continue
		}
		if _, known := checksumDigestSizes[algo]; !known {
			return "", fmt.Errorf("%w: unsupported trailer x-amz-checksum-%s", ErrInvalidChecksumHeader, algo)
		}
		return algo, nil
	}
	return "", nil
}

func writeChecksumHeaders(c *fiber.Ctx, algo, value string) {
	if algo == "" || value == "" {
		return
	}

	c.Set("x-amz-checksum-"+algo, value)
	c.Set("x-amz-checksum-type", checksumType(value))
}

func writeObjectChecksumHeaders(c *fiber.Ctx, algo, value string, partial bool) {
	if partial || !strings.EqualFold(c.Get("x-amz-checksum-mode"), "ENABLED") {
		return
	}
	writeChecksumHeaders(c, algo, value)
}

func checksumType(value string) string {
	if strings.Contains(value, "-") {
		return "COMPOSITE"
	}
	return "FULL_OBJECT"
}
