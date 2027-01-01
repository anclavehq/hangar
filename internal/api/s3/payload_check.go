package s3

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"
)

var (
	ErrContentSHA256Mismatch = errors.New("payload sha256 does not match x-amz-content-sha256")
	ErrBadDigest             = errors.New("payload md5 does not match Content-MD5")
	ErrInvalidDigest         = errors.New("content-md5 is not a valid base64 encoded md5 digest")
	ErrDecodedLengthMissing  = errors.New("x-amz-decoded-content-length required for aws-chunked payloads")
	ErrDecodedLengthInvalid  = errors.New("x-amz-decoded-content-length is not a valid length")
)

type checksumCheck struct {
	algo     string
	hash     hash.Hash
	expected func() (string, error)
}

type validatingReader struct {
	r          io.Reader
	sha        hash.Hash
	md5h       hash.Hash
	wantSHAHex string
	wantMD5B64 string
	checksums  []checksumCheck
	chunked    *chunkedReader
	trailerAlg string
	length     int64
	received   int64
	err        error
}

// Read keeps returning the error that ended the body: io.ReadFull drops an error that comes with
// the last bytes it asked for, so the failed check must still be there on the next read.
func (v *validatingReader) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}

	n, err := v.r.Read(p)
	if n > 0 {
		v.received += int64(n)
		v.write(p[:n])
	}

	if err != nil {
		v.err = v.end(err)
	}
	return n, v.err
}

// end never returns io.ErrUnexpectedEOF, which the readers of the body take for a short last block.
func (v *validatingReader) end(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: connection closed after %d bytes", ErrIncompleteBody, v.received)
	}
	if !errors.Is(err, io.EOF) {
		return err
	}

	if v.length >= 0 && v.received < v.length {
		return fmt.Errorf("%w: got %d of %d bytes", ErrIncompleteBody, v.received, v.length)
	}
	if verr := v.verify(); verr != nil {
		return verr
	}
	return io.EOF
}

func (v *validatingReader) write(b []byte) {
	if v.sha != nil {
		v.sha.Write(b)
	}
	if v.md5h != nil {
		v.md5h.Write(b)
	}
	for _, ck := range v.checksums {
		ck.hash.Write(b)
	}
}

func (v *validatingReader) verify() error {
	if v.sha != nil {
		got := hex.EncodeToString(v.sha.Sum(nil))
		if !strings.EqualFold(got, v.wantSHAHex) {
			return ErrContentSHA256Mismatch
		}
	}

	if v.md5h != nil {
		got := base64.StdEncoding.EncodeToString(v.md5h.Sum(nil))
		if got != v.wantMD5B64 {
			return ErrBadDigest
		}
	}

	if err := v.verifyNoUndeclaredTrailerChecksum(); err != nil {
		return err
	}

	for _, ck := range v.checksums {
		want, err := ck.expected()
		if err != nil {
			return err
		}

		got := base64.StdEncoding.EncodeToString(ck.hash.Sum(nil))
		if got != want {
			return fmt.Errorf("%w: x-amz-checksum-%s", ErrChecksumMismatch, ck.algo)
		}
	}

	return nil
}

func (v *validatingReader) verifyNoUndeclaredTrailerChecksum() error {
	if v.chunked == nil {
		return nil
	}

	for name := range v.chunked.trailers {
		algo, ok := strings.CutPrefix(name, "x-amz-checksum-")
		if ok && algo != v.trailerAlg {
			return fmt.Errorf("%w: trailer %s was not declared in x-amz-trailer", ErrInvalidChecksumHeader, name)
		}
	}

	return nil
}

func (v *validatingReader) addChecksum(algo string, expected func() (string, error)) {
	v.checksums = append(v.checksums, checksumCheck{algo: algo, hash: newChecksumHash(algo), expected: expected})
}

func (v *validatingReader) trailerChecksum(algo string) func() (string, error) {
	return func() (string, error) {
		value, ok := v.chunked.trailerValue("x-amz-checksum-" + algo)
		if !ok {
			return "", fmt.Errorf("%w: x-amz-checksum-%s", ErrChecksumTrailerMissing, algo)
		}
		if !validChecksumValue(algo, value) {
			return "", fmt.Errorf("%w: value for trailer x-amz-checksum-%s is invalid", ErrInvalidChecksumHeader, algo)
		}
		return value, nil
	}
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func parseContentMD5(c *fiber.Ctx) (string, error) {
	m := strings.TrimSpace(c.Get("Content-MD5"))
	if m == "" {
		return "", nil
	}

	raw, err := base64.StdEncoding.DecodeString(m)
	if err != nil || len(raw) != md5.Size {
		return "", ErrInvalidDigest
	}

	return m, nil
}

func parseDecodedContentLength(c *fiber.Ctx) (int64, error) {
	v := strings.TrimSpace(c.Get("x-amz-decoded-content-length"))
	if v == "" {
		return 0, ErrDecodedLengthMissing
	}

	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: %q", ErrDecodedLengthInvalid, v)
	}

	return n, nil
}

func (v *validatingReader) md5Digest() func() []byte {
	if v.md5h == nil {
		return nil
	}
	return func() []byte { return v.md5h.Sum(nil) }
}

func requestBody(c *fiber.Ctx) io.Reader {
	if req := c.Request(); !req.IsBodyStream() {
		return bytes.NewReader(req.Body())
	}
	return c.Request().BodyStream()
}

func prepareUploadBody(c *fiber.Ctx) (*validatingReader, int64, error) {
	if err := validateChecksumHeaders(c); err != nil {
		return nil, 0, err
	}

	wantMD5, err := parseContentMD5(c)
	if err != nil {
		return nil, 0, err
	}

	length := int64(c.Request().Header.ContentLength())

	vr := &validatingReader{r: requestBody(c), wantMD5B64: wantMD5, length: length}
	if wantMD5 != "" {
		vr.md5h = md5.New()
	}

	if algo, value := parseChecksum(c); value != "" {
		vr.addChecksum(algo, func() (string, error) { return value, nil })
	}

	ah, _ := c.Locals("s3_auth").(*AuthHeader)
	if ah != nil && ah.Streaming {
		declared, err := parseDecodedContentLength(c)
		if err != nil {
			return nil, 0, err
		}

		vr.chunked = newChunkedReader(vr.r, ah, declared)
		vr.r = vr.chunked
		vr.length = declared
		length = declared

		if ah.Trailer {
			algo, err := declaredTrailerChecksum(c)
			if err != nil {
				return nil, 0, err
			}
			vr.trailerAlg = algo
			if algo != "" {
				vr.addChecksum(algo, vr.trailerChecksum(algo))
			}
		}

		return vr, length, nil
	}

	if h := c.Get(headerContentSHA256); isHexSHA256(h) {
		vr.sha = sha256.New()
		vr.wantSHAHex = h
	}

	return vr, length, nil
}

func uploadBodyErrorResponse(c *fiber.Ctx, err error, resource string) (bool, error) {
	switch {
	case errors.Is(err, ErrContentSHA256Mismatch):
		return true, writeError(c, fiber.StatusBadRequest, "XAmzContentSHA256Mismatch", err.Error(), resource)
	case errors.Is(err, ErrBadDigest), errors.Is(err, ErrChecksumMismatch):
		return true, writeError(c, fiber.StatusBadRequest, "BadDigest", err.Error(), resource)
	case errors.Is(err, ErrInvalidDigest):
		return true, writeError(c, fiber.StatusBadRequest, "InvalidDigest", err.Error(), resource)
	case errors.Is(err, ErrInvalidChecksumHeader), errors.Is(err, ErrChecksumTrailerMissing):
		return true, writeError(c, fiber.StatusBadRequest, "InvalidRequest", err.Error(), resource)
	case errors.Is(err, ErrIncompleteBody):
		return true, writeError(c, fiber.StatusBadRequest, "IncompleteBody", err.Error(), resource)
	case errors.Is(err, ErrBodyExceedsDeclared):
		return true, writeError(c, fiber.StatusBadRequest, "EntityTooLarge", err.Error(), resource)
	case errors.Is(err, ErrDecodedLengthMissing):
		return true, writeError(c, fiber.StatusLengthRequired, "MissingContentLength", err.Error(), resource)
	case errors.Is(err, ErrDecodedLengthInvalid):
		return true, writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), resource)
	case errors.Is(err, os.ErrDeadlineExceeded):
		c.Context().SetConnectionClose()
		return true, writeError(c, fiber.StatusBadRequest, "RequestTimeout", "Your socket connection to the server was not read from or written to within the timeout period.", resource)
	}
	return false, nil
}
