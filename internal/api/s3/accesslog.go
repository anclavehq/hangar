package s3

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/sowahq/hangar/internal/service/accesslog"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/valyala/fasthttp"
)

func accessLogMiddleware(c *fiber.Ctx) error {
	start := time.Now()
	var reqIDBytes [8]byte
	_, _ = rand.Read(reqIDBytes[:])
	reqID := hex.EncodeToString(reqIDBytes[:])
	c.Locals("s3_req_id", reqID)

	c.Set("x-amz-request-id", reqID)
	c.Set("x-amz-id-2", reqID)

	err := c.Next()

	bucketName := c.Params("bucket")
	if bucketName == "" {
		return err
	}

	var accessKey string
	if k, ok := c.Locals("s3_key").(*auth.S3Key); ok && k != nil {
		accessKey = k.AccessKeyID
	}

	accesslog.Enqueue(accesslog.Record{
		When:         start,
		SourceBucket: strings.Clone(bucketName),
		RemoteIP:     strings.Clone(c.IP()),
		AccessKey:    accessKey,
		RequestID:    reqID,
		Method:       strings.Clone(c.Method()),
		Path:         string(c.Request().URI().Path()),
		Key:          uriEncode(objectKey(c), false),
		Status:       c.Response().StatusCode(),
		BytesSent:    responseBodyBytes(c.Response()),
		TotalMillis:  time.Since(start).Milliseconds(),
		UserAgent:    string(c.Request().Header.UserAgent()),
		Referer:      string(c.Request().Header.Referer()),
	})

	return err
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
