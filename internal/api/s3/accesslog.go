package s3

import (
	"crypto/rand"
	"encoding/binary"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/anclavehq/hangar/internal/service/accesslog"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

var (
	requestIDBase    = randomRequestIDBase()
	requestIDCounter atomic.Uint64
)

func randomRequestIDBase() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint64(b[:])
}

func nextRequestID() string {
	const hexDigits = "0123456789abcdef"

	v := requestIDBase + requestIDCounter.Add(1)
	var out [16]byte
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = hexDigits[v&0xf]
		v >>= 4
	}
	return string(out[:])
}

func accessLogMiddleware(c *fiber.Ctx) error {
	start := time.Now()
	reqID := nextRequestID()
	c.Locals("s3_req_id", reqID)

	c.Set("x-amz-request-id", reqID)
	c.Set("x-amz-id-2", reqID)

	err := c.Next()

	bucketName := c.Params("bucket")
	if bucketName == "" {
		return err
	}

	accessKey, ok := loggableRequester(c)
	if !ok || !bucketLoggingEnabled(bucketName) {
		return err
	}

	accesslog.Enqueue(accesslog.Record{
		When:         start,
		SourceBucket: strings.Clone(bucketName),
		RemoteIP:     clientip.Of(c),
		AccessKey:    accessKey,
		RequestID:    reqID,
		Method:       strings.Clone(c.Method()),
		Path:         string(c.Request().URI().Path()),
		Key:          uriEncode(objectKey(c), false),
		Status:       c.Response().StatusCode(),
		BytesSent:    responseBodyBytes(c.Response()),
		ObjectSize:   loggedObjectSize(c),
		TotalMillis:  time.Since(start).Milliseconds(),
		UserAgent:    string(c.Request().Header.UserAgent()),
		Referer:      string(c.Request().Header.Referer()),
	})

	return err
}

func loggableRequester(c *fiber.Ctx) (string, bool) {
	if k, ok := c.Locals("s3_key").(*auth.S3Key); ok && k != nil {
		return k.AccessKeyID, true
	}

	anonymous, _ := c.Locals("s3_anonymous").(bool)
	return "", anonymous && c.Response().StatusCode() < fiber.StatusBadRequest
}

func bucketLoggingEnabled(name string) bool {
	cfg, err := bucket.CachedLogging(name)
	if err != nil {
		return true
	}
	return cfg != nil && cfg.TargetBucket != name
}

func responseBodyBytes(resp *fasthttp.Response) int64 {
	if !resp.IsBodyStream() {
		return int64(len(resp.Body()))
	}
	if n := resp.Header.ContentLength(); n > 0 {
		return int64(n)
	}
	return 0
}

func loggedObjectSize(c *fiber.Ctx) int64 {
	if objectKey(c) == "" {
		return 0
	}

	switch c.Method() {
	case fiber.MethodGet, fiber.MethodHead:
		return servedObjectSize(c.Response())
	case fiber.MethodPut, fiber.MethodPost:
		return uploadedObjectSize(c)
	}
	return 0
}

func servedObjectSize(resp *fasthttp.Response) int64 {
	if contentRange := string(resp.Header.Peek(fiber.HeaderContentRange)); contentRange != "" {
		slash := strings.LastIndexByte(contentRange, '/')
		if total, err := strconv.ParseInt(contentRange[slash+1:], 10, 64); slash >= 0 && err == nil {
			return total
		}
		return 0
	}

	if resp.StatusCode() != fiber.StatusOK {
		return 0
	}
	if n := resp.Header.ContentLength(); n > 0 {
		return int64(n)
	}
	if !resp.IsBodyStream() {
		return int64(len(resp.Body()))
	}
	return 0
}

func uploadedObjectSize(c *fiber.Ctx) int64 {
	if decoded := c.Get("x-amz-decoded-content-length"); decoded != "" {
		if n, err := strconv.ParseInt(decoded, 10, 64); err == nil {
			return n
		}
	}

	if n := c.Request().Header.ContentLength(); n > 0 {
		return int64(n)
	}
	return 0
}
