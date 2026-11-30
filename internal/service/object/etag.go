package object

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/anclavehq/hangar/internal/storage"
)

func newMD5ETagReader(r io.Reader, precomputed func() []byte) (io.Reader, func() string) {
	if precomputed != nil {
		return r, func() string {
			return quotedETag(precomputed())
		}
	}

	h := md5.New()

	return storage.NewDigestReader(r, h), func() string {
		return quotedETag(h.Sum(nil))
	}
}

func quotedETag(digest []byte) string {
	return fmt.Sprintf("%q", hex.EncodeToString(digest))
}

func combineMD5PartETags(partETags []string) (string, error) {
	h := md5.New()

	for _, e := range partETags {
		raw, err := hex.DecodeString(stripETagQuotes(e))
		if err != nil {
			return "", fmt.Errorf("invalid part etag %q: %w", e, err)
		}
		h.Write(raw)
	}

	return fmt.Sprintf("\"%s-%d\"", hex.EncodeToString(h.Sum(nil)), len(partETags)), nil
}
